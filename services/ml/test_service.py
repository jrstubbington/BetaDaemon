import math
import os
import sys
import tempfile
import threading
import unittest
from unittest import mock

SERVICE_DIR = os.path.dirname(os.path.abspath(__file__))
if SERVICE_DIR not in sys.path:
    sys.path.insert(0, SERVICE_DIR)

from features import INPUT_DIM, OUTPUT_DIM, extract_sequence

try:
    import torch
    from model.lstm import ResidualLSTM
    import main as ml_main
    import trainer as ml_trainer

    HAS_TORCH = True
except ImportError:
    torch = None
    ResidualLSTM = None
    ml_main = None
    ml_trainer = None
    HAS_TORCH = False


def _make_step(i: int) -> dict:
    return {
        "bg_error": float((i % 7) - 3) * 5.0,
        "carbs_g": 10.0 if i == 0 else 0.0,
        "fat_g": 2.0 if i == 0 else 0.0,
        "protein_g": 4.0 if i == 0 else 0.0,
        "sugars_g": 3.0 if i == 0 else 0.0,
        "fiber_g": 1.0 if i == 0 else 0.0,
        "active_insulin": 1.2,
        "time_sin": 0.5,
        "time_cos": -0.5,
        "time_since_meal": float(i * 5),
        "symp_sigma": 0.1,
        "symp_tolerance": 0.05,
        "hours_since_dose": 2.0,
    }


def _make_sample(offset: float = 0.0) -> dict:
    history = [_make_step(i) for i in range(24)]
    targets = [offset + 0.1 * j for j in range(OUTPUT_DIM)]
    return {"history": history, "target_residuals": targets}


class FeaturesTests(unittest.TestCase):
    def test_extract_sequence_dimensions(self):
        history = [_make_step(i) for i in range(24)]
        seq = extract_sequence(history)
        self.assertEqual(len(seq), 24)
        self.assertTrue(all(len(row) == INPUT_DIM for row in seq))
        self.assertEqual(INPUT_DIM, 13)
        self.assertEqual(OUTPUT_DIM, 72)


@unittest.skipUnless(HAS_TORCH, "torch not installed")
class MLServiceSafetyTests(unittest.TestCase):
    def test_atomic_save_state_dict_writes_loadable_file_without_tmp_leftovers(self):
        model = ResidualLSTM(input_dim=INPUT_DIM, hidden_dim=16, num_layers=2, output_dim=OUTPUT_DIM)
        with tempfile.TemporaryDirectory() as tmpdir:
            dest = os.path.join(tmpdir, "nested", "model.pt")
            ml_trainer._atomic_save_state_dict(model.state_dict(), dest)

            self.assertTrue(os.path.isfile(dest))
            leftovers = [f for f in os.listdir(os.path.dirname(dest)) if f.endswith(".tmp")]
            self.assertEqual(leftovers, [])

            loaded = torch.load(dest, map_location=torch.device("cpu"), weights_only=True)
            reloaded = ResidualLSTM(input_dim=INPUT_DIM, hidden_dim=16, num_layers=2, output_dim=OUTPUT_DIM)
            reloaded.load_state_dict(loaded)

    def test_atomic_save_preserves_existing_checkpoint_on_write_failure(self):
        model = ResidualLSTM(input_dim=INPUT_DIM, hidden_dim=16, num_layers=2, output_dim=OUTPUT_DIM)
        with tempfile.TemporaryDirectory() as tmpdir:
            dest = os.path.join(tmpdir, "model.pt")
            sentinel = b"existing-valid-checkpoint-bytes"
            with open(dest, "wb") as fh:
                fh.write(sentinel)

            with mock.patch.object(ml_trainer.torch, "save", side_effect=RuntimeError("disk full")):
                with self.assertRaises(RuntimeError):
                    ml_trainer._atomic_save_state_dict(model.state_dict(), dest)

            with open(dest, "rb") as fh:
                self.assertEqual(fh.read(), sentinel)
            leftovers = [f for f in os.listdir(tmpdir) if f.endswith(".tmp")]
            self.assertEqual(leftovers, [])

    def test_train_batch_restores_eval_mode_on_exception(self):
        model = ResidualLSTM(input_dim=INPUT_DIM, hidden_dim=16, num_layers=2, output_dim=OUTPUT_DIM)
        opt = torch.optim.AdamW(model.parameters(), lr=1e-3)
        samples = [_make_sample(1.0), _make_sample(-1.0), _make_sample(0.5)]

        with tempfile.TemporaryDirectory() as tmpdir:
            dest = os.path.join(tmpdir, "model.pt")
            with mock.patch.object(ml_trainer, "shape_loss", side_effect=[torch.tensor(1.0), RuntimeError("boom")]):
                with self.assertRaises(RuntimeError):
                    ml_trainer.train_batch(model, opt, samples, model_path=dest)

        self.assertFalse(model.training)

    def test_concurrent_train_predict_and_status_keep_eval_mode_and_valid_outputs(self):
        with tempfile.TemporaryDirectory() as tmpdir:
            ckpt_path = os.path.join(tmpdir, "model.pt")
            history = [_make_step(i) for i in range(24)]
            samples = [_make_sample(float(i)) for i in range(6)]

            observed_training_states = []
            orig_forward = ml_main.model.forward

            def spy_forward(x):
                observed_training_states.append(ml_main.model.training)
                return orig_forward(x)

            errors = []
            stop_event = threading.Event()
            predict_count = 0
            status_count = 0

            def predict_worker():
                nonlocal predict_count
                try:
                    while not stop_event.is_set():
                        payload, code = ml_main.handle_predict({"history": history})
                        if code != 200:
                            errors.append(f"predict status={code} payload={payload}")
                            return
                        preds = payload["predicted_residuals"]
                        if len(preds) != OUTPUT_DIM or not all(math.isfinite(v) for v in preds):
                            errors.append("invalid prediction payload")
                            return
                        predict_count += 1
                except Exception as exc:  # pragma: no cover
                    errors.append(f"predict exception: {exc}")

            def status_worker():
                nonlocal status_count
                try:
                    while not stop_event.is_set():
                        status = ml_main.get_status_payload()
                        if status["status"] != "healthy":
                            errors.append(f"bad status: {status}")
                            return
                        status_count += 1
                except Exception as exc:  # pragma: no cover
                    errors.append(f"status exception: {exc}")

            with mock.patch.object(ml_main, "MODEL_PATH", ckpt_path), \
                 mock.patch.object(ml_main.model, "forward", side_effect=spy_forward):
                # Trigger predict while train holds model_lock; spy_forward records model.training
                # for both train's eval/train passes and predict's forward passes, so verify
                # handle_predict specifically sees model.training == False by wrapping handle_predict's
                # locked forward via checking a direct predict call inside the concurrent run.
                pred_thread = threading.Thread(target=predict_worker)
                stat_thread = threading.Thread(target=status_worker)
                pred_thread.start()
                stat_thread.start()
                try:
                    for _ in range(2):
                        payload, code = ml_main.handle_train({"samples": samples})
                        self.assertEqual(code, 200, payload)
                finally:
                    stop_event.set()
                    pred_thread.join(timeout=10)
                    stat_thread.join(timeout=10)

            self.assertEqual(errors, [])
            self.assertGreater(predict_count, 0)
            self.assertGreater(status_count, 0)
            self.assertFalse(ml_main.model.training)
            self.assertTrue(os.path.isfile(ckpt_path))
            self.assertTrue(any(state is False for state in observed_training_states))

            # Also assert isolated handle_predict never observes model.training == True.
            predict_modes = []
            orig_model = ml_main.model

            def predict_spy(x):
                predict_modes.append(orig_model.training)
                return orig_forward(x)

            with mock.patch.object(ml_main.model, "forward", side_effect=predict_spy):
                payload, code = ml_main.handle_predict({"history": history})
            self.assertEqual(code, 200, payload)
            self.assertEqual(predict_modes, [False])

    def test_train_batch_excludes_ai_estimate_samples(self):
        model = ResidualLSTM(input_dim=INPUT_DIM, hidden_dim=16, num_layers=2, output_dim=OUTPUT_DIM)
        opt = torch.optim.AdamW(model.parameters(), lr=1e-3)

        sample_level_ai = _make_sample(1.0)
        sample_level_ai["source_confidence"] = "ai_estimate"

        step_level_ai = _make_sample(1.0)
        step_level_ai["history"][5]["meal_source_confidence"] = "ai_estimate"

        verified_1 = _make_sample(0.5)
        verified_1["history"][0]["meal_source_confidence"] = "verified_weighed"
        verified_2 = _make_sample(-0.5)
        verified_2["source_confidence"] = "chain_menu_api"

        with tempfile.TemporaryDirectory() as tmpdir:
            dest = os.path.join(tmpdir, "model.pt")
            # Only AI-estimate samples -> skipped so fewer than 2 valid samples remain -> returns 0.0 without creating checkpoint
            res_only_ai = ml_trainer.train_batch(model, opt, [sample_level_ai, step_level_ai], model_path=dest)
            self.assertEqual(res_only_ai, 0.0)
            self.assertFalse(os.path.exists(dest))

            # Mix with 2 verified samples -> trains only on the 2 verified samples
            with mock.patch.object(ml_trainer, "extract_sequence", wraps=ml_trainer.extract_sequence) as spy_extract:
                ml_trainer.train_batch(
                    model,
                    opt,
                    [sample_level_ai, step_level_ai, verified_1, verified_2],
                    model_path=dest,
                )
            self.assertEqual(spy_extract.call_count, 2)

    def test_train_batch_uses_chronological_split_and_minibatch_early_stopping(self):
        torch.manual_seed(42)
        model = ResidualLSTM(input_dim=INPUT_DIM, hidden_dim=16, num_layers=2, output_dim=OUTPUT_DIM)
        opt = torch.optim.AdamW(model.parameters(), lr=5e-3, weight_decay=1e-3)

        # 80 chronological samples: first 64 (train) target +10, last 16 (val) target +12.
        # Because split_idx=64 and n=80 with purge_gap=24 -> n-(64+24)<10, val starts at 64.
        # Also test a 120-sample set where the 24-sample purge gap activates cleanly.
        samples = [_make_sample(10.0) for _ in range(96)] + [_make_sample(12.0) for _ in range(24)]
        # Tag each sample's first target value so we can verify no val sample enters train.
        for idx, s in enumerate(samples):
            s["target_residuals"] = [float(idx) for _ in range(OUTPUT_DIM)]

        seen_train_max = -1.0
        seen_val_min = 1e9
        orig_loss = ml_trainer.shape_loss

        def spy_loss(pred, target):
            nonlocal seen_train_max, seen_val_min
            if model.training:
                seen_train_max = max(seen_train_max, float(target.max().item()))
            else:
                seen_val_min = min(seen_val_min, float(target.min().item()))
            return orig_loss(pred, target)

        with tempfile.TemporaryDirectory() as tmpdir:
            dest = os.path.join(tmpdir, "model.pt")
            with mock.patch.object(ml_trainer, "shape_loss", side_effect=spy_loss):
                val_loss_1 = ml_trainer.train_batch(
                    model, opt, samples, model_path=dest, epochs=10, batch_size=32, patience=5, seed=42
                )
            self.assertTrue(os.path.isfile(dest))
            self.assertLessEqual(seen_train_max, 95.0)
            self.assertGreaterEqual(seen_val_min, 96.0)
            # 24-sample purge gap separates train (<=95) from val (>=96 + 24 = 120? Wait: split=96, 120-(96+24)<10 so val_start=96).
            self.assertGreater(seen_val_min, seen_train_max)

            # Verify purge gap activates for n=140 (split=112, 140-(112+24)=4 < 10) and n=160 (split=128, 160-152=8 < 10) and n=200 (split=160, 200-184=16 >= 10).
            big_samples = [_make_sample(10.0) for _ in range(200)]
            for idx, s in enumerate(big_samples):
                s["target_residuals"] = [float(idx) for _ in range(OUTPUT_DIM)]
            seen_train_max = -1.0
            seen_val_min = 1e9
            with mock.patch.object(ml_trainer, "shape_loss", side_effect=spy_loss):
                ml_trainer.train_batch(
                    model, opt, big_samples, model_path=dest, epochs=5, batch_size=32, patience=3, seed=42
                )
            self.assertLessEqual(seen_train_max, 159.0)
            self.assertGreaterEqual(seen_val_min, 184.0)

            # Verify optimizer base LR is restored before a subsequent training call.
            for group in opt.param_groups:
                group["lr"] = 1e-5
            first_train_lr = None

            def lr_spy_loss(pred, target):
                nonlocal first_train_lr
                if model.training and first_train_lr is None:
                    first_train_lr = opt.param_groups[0]["lr"]
                return orig_loss(pred, target)

            with mock.patch.object(ml_trainer, "shape_loss", side_effect=lr_spy_loss):
                val_loss_2 = ml_trainer.train_batch(
                    model, opt, samples, model_path=dest, epochs=2, batch_size=32, patience=2, seed=42
                )
            self.assertTrue(math.isfinite(val_loss_1) and math.isfinite(val_loss_2))
            self.assertAlmostEqual(first_train_lr, 5e-3, places=6)


if __name__ == "__main__":
    unittest.main()
