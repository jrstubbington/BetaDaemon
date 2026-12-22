import copy
import os
import tempfile
import torch
import torch.nn as nn
from torch.utils.data import DataLoader, TensorDataset

from features import OUTPUT_DIM, TARGET_SCALE, extract_sequence

# Checkpoint path: honor MODEL_DIR (set to /models in the Dockerfile and
# /data/models by compose/k8s) while preserving the historical relative
# model.pt behavior when MODEL_DIR is unset. Must match main.py.
MODEL_PATH = os.path.join(os.environ.get("MODEL_DIR", "."), "model.pt")


def shape_loss(pred, target):
    pred_s = pred / TARGET_SCALE
    target_s = target / TARGET_SCALE
    mse = nn.MSELoss()(pred_s, target_s)
    # Differences between consecutive time steps represent residual slope
    pred_diff = pred_s[:, 1:] - pred_s[:, :-1]
    target_diff = target_s[:, 1:] - target_s[:, :-1]
    diff_loss = nn.MSELoss()(pred_diff, target_diff)
    return mse + (diff_loss * 5.0)


def _atomic_save_state_dict(state_dict, dest_path):
    """Write a PyTorch state dict to a same-filesystem temp file and atomically replace dest_path."""
    abs_dest = os.path.abspath(dest_path)
    parent = os.path.dirname(abs_dest)
    os.makedirs(parent, exist_ok=True)
    tmp_file = tempfile.NamedTemporaryFile(
        dir=parent,
        prefix=".model.pt.",
        suffix=".tmp",
        delete=False,
    )
    tmp_path = tmp_file.name
    try:
        try:
            torch.save(state_dict, tmp_file)
            tmp_file.flush()
            os.fsync(tmp_file.fileno())
        finally:
            tmp_file.close()
        os.replace(tmp_path, abs_dest)
    except BaseException:
        if os.path.exists(tmp_path):
            try:
                os.unlink(tmp_path)
            except OSError:
                pass
        raise


def _is_ai_estimate_sample(sample):
    if str(sample.get("source_confidence", "") or "").strip().lower() == "ai_estimate":
        return True
    for step in sample.get("history", []) or []:
        if isinstance(step, dict) and str(step.get("meal_source_confidence", "") or "").strip().lower() == "ai_estimate":
            return True
    return False


def train_batch(
    model,
    optimizer,
    samples,
    model_path=None,
    epochs=120,
    batch_size=32,
    patience=20,
    seed=42,
):
    if not samples or len(samples) < 2:
        return 0.0

    target_path = model_path or MODEL_PATH
    criterion = shape_loss

    # Pre-process all samples in chronological order, excluding ai_estimate meals
    X_all = []
    Y_all = []
    for sample in samples:
        if _is_ai_estimate_sample(sample):
            continue
        hist_seq_raw = sample.get("history", [])
        targets = sample.get("target_residuals", [])
        if len(hist_seq_raw) != 24 or len(targets) != OUTPUT_DIM:
            continue

        X_all.append(extract_sequence(hist_seq_raw))
        Y_all.append(targets)

    if len(X_all) < 2:
        return 0.0

    X_all = torch.tensor(X_all, dtype=torch.float32)
    Y_all = torch.tensor(Y_all, dtype=torch.float32)

    # Strictly chronological 80/20 split (never shuffle across train/val).
    # When enough samples exist, insert a 24-sample (6h) purge gap so adjacent
    # overlapping 6h target horizons cannot leak across the split boundary.
    n = len(X_all)
    split_idx = int(n * 0.8)
    if split_idx == 0:
        split_idx = 1
    if split_idx == n:
        split_idx = n - 1

    purge_gap = 24
    val_start = split_idx
    if n >= 60 and n - (split_idx + purge_gap) >= 10:
        val_start = split_idx + purge_gap

    X_train, Y_train = X_all[:split_idx], Y_all[:split_idx]
    X_val, Y_val = X_all[val_start:], Y_all[val_start:]

    # Restore base LR on each training cycle so prior CosineAnnealingLR runs
    # don't leave optimizer param_groups pinned at eta_min across /train calls.
    for group in optimizer.param_groups:
        base_lr = group.setdefault("initial_lr", float(group.get("lr", 1e-3)))
        group["lr"] = base_lr

    scheduler = torch.optim.lr_scheduler.CosineAnnealingLR(
        optimizer,
        T_max=max(1, epochs),
        eta_min=1e-5,
    )

    use_minibatch = batch_size > 0 and split_idx > batch_size
    if use_minibatch:
        gen = torch.Generator()
        gen.manual_seed(seed)
        loader = DataLoader(
            TensorDataset(X_train, Y_train),
            batch_size=batch_size,
            shuffle=True,
            generator=gen,
        )

    try:
        # 1. Baseline Evaluation
        model.eval()
        with torch.no_grad():
            base_pred = model(X_val)
            baseline_val_loss = criterion(base_pred, Y_val).item()

        best_weights = copy.deepcopy(model.state_dict())
        best_val_loss = baseline_val_loss
        bad_epochs = 0

        # 2. Train on Chronological Training Set (mini-batch AdamW + cosine LR + early stopping)
        for _ in range(epochs):
            model.train()
            if use_minibatch:
                for xb, yb in loader:
                    optimizer.zero_grad()
                    pred = model(xb)
                    loss = criterion(pred, yb)
                    loss.backward()
                    torch.nn.utils.clip_grad_norm_(model.parameters(), 1.0)
                    optimizer.step()
            else:
                optimizer.zero_grad()
                pred = model(X_train)
                loss = criterion(pred, Y_train)
                loss.backward()
                torch.nn.utils.clip_grad_norm_(model.parameters(), 1.0)
                optimizer.step()

            scheduler.step()

            model.eval()
            with torch.no_grad():
                new_pred = model(X_val)
                val_loss = criterion(new_pred, Y_val).item()

            if val_loss < best_val_loss - 1e-5:
                best_val_loss = val_loss
                best_weights = copy.deepcopy(model.state_dict())
                bad_epochs = 0
            else:
                bad_epochs += 1
                if patience > 0 and bad_epochs >= patience:
                    break

        # 4. Election
        model.load_state_dict(best_weights)
    finally:
        model.eval()

    if best_val_loss < baseline_val_loss:
        print(f"[Trainer] Challenger wins! Val Loss: {baseline_val_loss:.4f} -> {best_val_loss:.4f}")
        try:
            _atomic_save_state_dict(model.state_dict(), target_path)
        except Exception as e:
            print(f"Failed to save model: {e}")
        return best_val_loss
    else:
        if not os.path.exists(target_path):
            print(f"[Trainer] Model did not beat baseline, bootstrapping model checkpoint. Val Loss: {baseline_val_loss:.4f}")
            try:
                _atomic_save_state_dict(model.state_dict(), target_path)
            except Exception as e:
                print(f"Failed to save model: {e}")
            return baseline_val_loss
        else:
            print(f"[Trainer] Champion retained. Val Loss: {baseline_val_loss:.4f} vs New: {best_val_loss:.4f}")
            return baseline_val_loss

