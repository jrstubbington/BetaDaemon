import argparse
import copy
import json
import math
import os
import random
import sys

# Avoid OpenBLAS/OMP spinlock contention on small (B, 32) batch LSTM matmuls.
os.environ.setdefault("OPENBLAS_NUM_THREADS", "1")
os.environ.setdefault("OMP_NUM_THREADS", "1")
os.environ.setdefault("MKL_NUM_THREADS", "1")

import numpy as np

try:
    import torch
    import torch.nn.functional as F
    from model.lstm import ResidualLSTM
    HAS_TORCH = True
except ImportError:
    torch = None
    F = None
    ResidualLSTM = None
    HAS_TORCH = False

SCRIPT_DIR = os.path.dirname(os.path.abspath(__file__))
if SCRIPT_DIR not in sys.path:
    sys.path.insert(0, SCRIPT_DIR)

from features import INPUT_DIM, OUTPUT_DIM, TARGET_SCALE, extract_sequence


def _sigmoid(x: np.ndarray) -> np.ndarray:
    # Numerically stable sigmoid for float64 arrays.
    pos = x >= 0
    neg = ~pos
    out = np.empty_like(x, dtype=np.float64)
    out[pos] = 1.0 / (1.0 + np.exp(-x[pos]))
    exp_x = np.exp(x[neg])
    out[neg] = exp_x / (1.0 + exp_x)
    return out


class NumpyResidualLSTM:
    """
    Vectorized batch-matrix pure-NumPy implementation of the 2-layer ResidualLSTM
    matching services/ml/model/lstm.py (2 stacked LSTMs + dropout + Linear head),
    used automatically when PyTorch is unavailable.
    """

    def __init__(
        self,
        input_dim: int = INPUT_DIM,
        hidden_dim: int = 32,
        num_layers: int = 2,
        output_dim: int = OUTPUT_DIM,
        dropout: float = 0.20,
        seed: int = 42,
    ):
        if num_layers != 2:
            raise ValueError("NumpyResidualLSTM supports num_layers=2")
        self.input_dim = input_dim
        self.hidden_dim = hidden_dim
        self.num_layers = num_layers
        self.output_dim = output_dim
        self.dropout = float(dropout)
        self.rng = np.random.default_rng(seed)

        def xavier(fan_in: int, fan_out: int) -> np.ndarray:
            limit = math.sqrt(6.0 / float(fan_in + fan_out))
            return self.rng.uniform(-limit, limit, size=(fan_in, fan_out)).astype(np.float64)

        b0 = np.zeros((4 * hidden_dim,), dtype=np.float64)
        b0[hidden_dim : 2 * hidden_dim] = 1.0  # Forget-gate bias initialization (+1)
        b1 = np.zeros((4 * hidden_dim,), dtype=np.float64)
        b1[hidden_dim : 2 * hidden_dim] = 1.0

        self.params = {
            "W_ih_0": xavier(input_dim, 4 * hidden_dim),
            "W_hh_0": xavier(hidden_dim, 4 * hidden_dim),
            "b_0": b0,
            "W_ih_1": xavier(hidden_dim, 4 * hidden_dim),
            "W_hh_1": xavier(hidden_dim, 4 * hidden_dim),
            "b_1": b1,
            "W_fc": xavier(hidden_dim, output_dim),
            "b_fc": np.zeros((output_dim,), dtype=np.float64),
        }
        self._cache = None

    def get_state(self) -> dict:
        return {k: v.copy() for k, v in self.params.items()}

    def load_state(self, state: dict) -> None:
        self.params = {k: v.copy() for k, v in state.items()}

    def _lstm_layer_forward(self, X: np.ndarray, W_ih: np.ndarray, W_hh: np.ndarray, b: np.ndarray):
        B, T, _ = X.shape
        H = self.hidden_dim
        h_prev = np.zeros((B, H), dtype=np.float64)
        c_prev = np.zeros((B, H), dtype=np.float64)
        H_out = np.empty((B, T, H), dtype=np.float64)
        step_cache = []

        for t in range(T):
            x_t = X[:, t, :]
            z = x_t @ W_ih + h_prev @ W_hh + b
            i = _sigmoid(z[:, :H])
            f = _sigmoid(z[:, H : 2 * H])
            g = np.tanh(z[:, 2 * H : 3 * H])
            o = _sigmoid(z[:, 3 * H : 4 * H])
            c_t = f * c_prev + i * g
            tanh_c = np.tanh(c_t)
            h_t = o * tanh_c
            H_out[:, t, :] = h_t
            step_cache.append((x_t, h_prev, c_prev, i, f, g, o, tanh_c))
            h_prev = h_t
            c_prev = c_t

        return H_out, step_cache

    def _lstm_layer_backward(
        self,
        dH_seq: np.ndarray,
        step_cache: list,
        W_ih: np.ndarray,
        W_hh: np.ndarray,
    ):
        T = len(step_cache)
        B, _, H = dH_seq.shape
        D_in = W_ih.shape[0]

        dW_ih = np.zeros_like(W_ih)
        dW_hh = np.zeros_like(W_hh)
        db = np.zeros((4 * H,), dtype=np.float64)
        dX = np.empty((B, T, D_in), dtype=np.float64)

        dh_next = np.zeros((B, H), dtype=np.float64)
        dc_next = np.zeros((B, H), dtype=np.float64)

        for t in range(T - 1, -1, -1):
            x_t, h_prev, c_prev, i, f, g, o, tanh_c = step_cache[t]
            dh = dH_seq[:, t, :] + dh_next
            do = dh * tanh_c
            dc = dh * o * (1.0 - tanh_c * tanh_c) + dc_next
            df = dc * c_prev
            di = dc * g
            dg = dc * i
            dc_next = dc * f

            dz_i = di * i * (1.0 - i)
            dz_f = df * f * (1.0 - f)
            dz_g = dg * (1.0 - g * g)
            dz_o = do * o * (1.0 - o)
            dz = np.concatenate([dz_i, dz_f, dz_g, dz_o], axis=1)

            dW_ih += x_t.T @ dz
            dW_hh += h_prev.T @ dz
            db += dz.sum(axis=0)

            dh_next = dz @ W_hh.T
            dX[:, t, :] = dz @ W_ih.T

        return dX, dW_ih, dW_hh, db

    def forward(self, X: np.ndarray, training: bool = False) -> np.ndarray:
        X = np.asarray(X, dtype=np.float64)
        p = self.params
        H0_out, cache0 = self._lstm_layer_forward(X, p["W_ih_0"], p["W_hh_0"], p["b_0"])

        use_drop = training and self.dropout > 0.0
        if use_drop:
            keep = 1.0 - self.dropout
            drop_mask_0 = (self.rng.random(H0_out.shape) >= self.dropout).astype(np.float64) / keep
            X1 = H0_out * drop_mask_0
        else:
            drop_mask_0 = None
            X1 = H0_out

        H1_out, cache1 = self._lstm_layer_forward(X1, p["W_ih_1"], p["W_hh_1"], p["b_1"])
        last_h1 = H1_out[:, -1, :]

        if use_drop:
            keep = 1.0 - self.dropout
            drop_mask_fc = (self.rng.random(last_h1.shape) >= self.dropout).astype(np.float64) / keep
            fc_in = last_h1 * drop_mask_fc
        else:
            drop_mask_fc = None
            fc_in = last_h1

        pred = fc_in @ p["W_fc"] + p["b_fc"]
        if training:
            self._cache = (cache0, drop_mask_0, cache1, drop_mask_fc, fc_in, H1_out.shape)
        return pred

    def backward(self, d_pred: np.ndarray) -> dict:
        if self._cache is None:
            raise RuntimeError("backward called without training forward pass")
        cache0, drop_mask_0, cache1, drop_mask_fc, fc_in, h1_shape = self._cache
        p = self.params

        dW_fc = fc_in.T @ d_pred
        db_fc = d_pred.sum(axis=0)
        d_fc_in = d_pred @ p["W_fc"].T
        d_last_h1 = d_fc_in * drop_mask_fc if drop_mask_fc is not None else d_fc_in

        dH1_seq = np.zeros(h1_shape, dtype=np.float64)
        dH1_seq[:, -1, :] = d_last_h1

        dX1, dW_ih_1, dW_hh_1, db_1 = self._lstm_layer_backward(
            dH1_seq, cache1, p["W_ih_1"], p["W_hh_1"]
        )
        dH0_seq = dX1 * drop_mask_0 if drop_mask_0 is not None else dX1

        _, dW_ih_0, dW_hh_0, db_0 = self._lstm_layer_backward(
            dH0_seq, cache0, p["W_ih_0"], p["W_hh_0"]
        )

        return {
            "W_ih_0": dW_ih_0,
            "W_hh_0": dW_hh_0,
            "b_0": db_0,
            "W_ih_1": dW_ih_1,
            "W_hh_1": dW_hh_1,
            "b_1": db_1,
            "W_fc": dW_fc,
            "b_fc": db_fc,
        }


def masked_residual_loss_and_grad_np(
    pred: np.ndarray,
    target: np.ndarray,
    mask: np.ndarray,
):
    pred_s = pred / TARGET_SCALE
    target_s = target / TARGET_SCALE
    m = mask.astype(np.float64)
    denom = max(float(m.sum()), 1.0)

    diff = pred_s - target_s
    abs_d = np.abs(diff)
    huber = np.where(abs_d < 1.0, 0.5 * diff * diff, abs_d - 0.5)
    point_loss = float((huber * m).sum() / denom)
    d_huber = np.where(abs_d < 1.0, diff, np.sign(diff))
    d_pred_s = (d_huber * m) / denom

    diff_mask = m[:, 1:] * m[:, :-1]
    diff_denom = max(float(diff_mask.sum()), 1.0)
    err_diff = (pred_s[:, 1:] - pred_s[:, :-1]) - (target_s[:, 1:] - target_s[:, :-1])
    slope_loss = float(((err_diff * err_diff) * diff_mask).sum() / diff_denom)

    d_err_diff = (2.0 * err_diff * diff_mask) / diff_denom
    d_pred_s[:, 1:] += 5.0 * d_err_diff
    d_pred_s[:, :-1] -= 5.0 * d_err_diff

    loss = point_loss + 5.0 * slope_loss
    d_pred = d_pred_s / TARGET_SCALE
    return loss, d_pred


def build_arrays(sample_list: list):
    xs, ys, ms = [], [], []
    for s in sample_list:
        hist = s.get("history", [])
        targ = s.get("target_residuals", [])
        mask = s.get("target_mask")
        if len(hist) != 24 or len(targ) != OUTPUT_DIM:
            continue
        if mask is None or len(mask) != OUTPUT_DIM:
            mask = [1.0] * OUTPUT_DIM
        else:
            mask = [1.0 if bool(v) else 0.0 for v in mask]
        xs.append(extract_sequence(hist))
        ys.append([float(v) for v in targ])
        ms.append(mask)
    if not xs:
        return None, None, None
    return (
        np.asarray(xs, dtype=np.float64),
        np.asarray(ys, dtype=np.float64),
        np.asarray(ms, dtype=np.float64),
    )


def _train_fresh_model_np(
    train_samples: list,
    val_samples: list,
    seed: int,
    epochs: int,
    hidden_dim: int,
    dropout: float,
    weight_decay: float,
):
    model = NumpyResidualLSTM(
        input_dim=INPUT_DIM,
        hidden_dim=hidden_dim,
        num_layers=2,
        output_dim=OUTPUT_DIM,
        dropout=dropout,
        seed=seed,
    )

    X_tr, Y_tr, M_tr = build_arrays(train_samples)
    if X_tr is None:
        return model, {"train_loss": None, "val_loss": None, "best_epoch": 0}

    use_val = len(val_samples) > 0
    X_va, Y_va, M_va = build_arrays(val_samples) if use_val else (None, None, None)
    if X_va is None:
        use_val = False

    lr_max = 2e-3
    beta1 = 0.9
    beta2 = 0.999
    eps = 1e-8
    m_state = {k: np.zeros_like(v) for k, v in model.params.items()}
    v_state = {k: np.zeros_like(v) for k, v in model.params.items()}

    best_weights = model.get_state()
    best_val = float("inf")
    best_epoch = 0
    last_train_loss = 0.0

    for ep in range(1, epochs + 1):
        lr = 0.5 * lr_max * (1.0 + math.cos(math.pi * float(ep - 1) / float(max(1, epochs))))
        pred = model.forward(X_tr, training=True)
        loss, d_pred = masked_residual_loss_and_grad_np(pred, Y_tr, M_tr)
        grads = model.backward(d_pred)
        last_train_loss = loss

        total_sq = sum(float(np.sum(g * g)) for g in grads.values())
        grad_norm = math.sqrt(total_sq)
        clip_scale = 1.0 / grad_norm if grad_norm > 1.0 else 1.0

        bc1 = 1.0 - (beta1 ** ep)
        bc2 = 1.0 - (beta2 ** ep)
        for k, param in model.params.items():
            g = grads[k] * clip_scale
            m_state[k] = beta1 * m_state[k] + (1.0 - beta1) * g
            v_state[k] = beta2 * v_state[k] + (1.0 - beta2) * (g * g)
            m_hat = m_state[k] / bc1
            v_hat = v_state[k] / bc2
            param *= 1.0 - lr * weight_decay
            param -= lr * m_hat / (np.sqrt(v_hat) + eps)

        if use_val:
            vp = model.forward(X_va, training=False)
            vloss, _ = masked_residual_loss_and_grad_np(vp, Y_va, M_va)
            if vloss < best_val:
                best_val = vloss
                best_weights = model.get_state()
                best_epoch = ep

    if use_val:
        model.load_state(best_weights)
    else:
        best_epoch = epochs
        best_val = last_train_loss

    return model, {
        "train_samples": int(len(X_tr)),
        "val_samples": int(len(X_va)) if use_val else 0,
        "train_loss": round(last_train_loss, 4),
        "val_loss": round(best_val, 4),
        "best_epoch": best_epoch,
    }


def _predict_context_np(model: NumpyResidualLSTM, context_steps: list) -> list:
    if len(context_steps) != 24:
        return [0.0] * OUTPUT_DIM
    x = np.asarray([extract_sequence(context_steps)], dtype=np.float64)
    pred = model.forward(x, training=False)[0]
    return [float(v) for v in pred.tolist()]


def masked_residual_loss(pred, target, mask):
    pred_s = pred / TARGET_SCALE
    target_s = target / TARGET_SCALE
    m = mask.float()
    denom = m.sum().clamp(min=1.0)

    huber = F.smooth_l1_loss(pred_s, target_s, reduction="none", beta=1.0)
    point_loss = (huber * m).sum() / denom

    diff_mask = m[:, 1:] * m[:, :-1]
    diff_denom = diff_mask.sum().clamp(min=1.0)
    pred_diff = pred_s[:, 1:] - pred_s[:, :-1]
    target_diff = target_s[:, 1:] - target_s[:, :-1]
    slope_loss = (((pred_diff - target_diff) ** 2) * diff_mask).sum() / diff_denom

    return point_loss + 5.0 * slope_loss


def build_tensors(sample_list: list):
    xs, ys, ms = build_arrays(sample_list)
    if xs is None:
        return None, None, None
    return (
        torch.tensor(xs, dtype=torch.float32),
        torch.tensor(ys, dtype=torch.float32),
        torch.tensor(ms, dtype=torch.float32),
    )


def _train_fresh_model_torch(
    train_samples: list,
    val_samples: list,
    seed: int,
    epochs: int,
    hidden_dim: int,
    dropout: float,
    weight_decay: float,
):
    torch.manual_seed(seed)
    model = ResidualLSTM(
        input_dim=INPUT_DIM,
        hidden_dim=hidden_dim,
        num_layers=2,
        output_dim=OUTPUT_DIM,
        dropout=dropout,
    )

    X_tr, Y_tr, M_tr = build_tensors(train_samples)
    if X_tr is None:
        return model, {"train_loss": None, "val_loss": None, "best_epoch": 0}

    use_val = len(val_samples) > 0
    X_va, Y_va, M_va = build_tensors(val_samples) if use_val else (None, None, None)
    if X_va is None:
        use_val = False

    opt = torch.optim.AdamW(model.parameters(), lr=2e-3, weight_decay=weight_decay)
    sched = torch.optim.lr_scheduler.CosineAnnealingLR(opt, T_max=max(1, epochs))

    best_weights = copy.deepcopy(model.state_dict())
    best_val = float("inf")
    best_epoch = 0
    last_train_loss = 0.0

    for ep in range(1, epochs + 1):
        model.train()
        opt.zero_grad()
        pred = model(X_tr)
        loss = masked_residual_loss(pred, Y_tr, M_tr)
        loss.backward()
        torch.nn.utils.clip_grad_norm_(model.parameters(), 1.0)
        opt.step()
        sched.step()
        last_train_loss = float(loss.item())

        if use_val:
            model.eval()
            with torch.no_grad():
                vp = model(X_va)
                vloss = float(masked_residual_loss(vp, Y_va, M_va).item())
            if vloss < best_val:
                best_val = vloss
                best_weights = copy.deepcopy(model.state_dict())
                best_epoch = ep

    if use_val:
        model.load_state_dict(best_weights)
    else:
        best_epoch = epochs
        best_val = last_train_loss

    model.eval()
    return model, {
        "train_samples": int(len(X_tr)),
        "val_samples": int(len(X_va)) if use_val else 0,
        "train_loss": round(last_train_loss, 4),
        "val_loss": round(best_val, 4),
        "best_epoch": best_epoch,
    }


def _predict_context_torch(model, context_steps: list) -> list:
    if len(context_steps) != 24:
        return [0.0] * OUTPUT_DIM
    x = torch.tensor([extract_sequence(context_steps)], dtype=torch.float32)
    model.eval()
    with torch.no_grad():
        pred = model(x)[0].tolist()
    return [float(v) for v in pred]


def train_fresh_model(
    train_samples: list,
    val_samples: list,
    seed: int,
    epochs: int,
    hidden_dim: int,
    dropout: float,
    weight_decay: float,
):
    if HAS_TORCH:
        return _train_fresh_model_torch(
            train_samples, val_samples, seed, epochs, hidden_dim, dropout, weight_decay
        )
    return _train_fresh_model_np(
        train_samples, val_samples, seed, epochs, hidden_dim, dropout, weight_decay
    )


def predict_context(model, context_steps: list) -> list:
    if HAS_TORCH:
        return _predict_context_torch(model, context_steps)
    return _predict_context_np(model, context_steps)


def run_self_test() -> int:
    rng = np.random.default_rng(7)
    B, T, D, H, O = 3, 6, 13, 8, 12
    model = NumpyResidualLSTM(input_dim=D, hidden_dim=H, num_layers=2, output_dim=O, dropout=0.0, seed=7)
    X = rng.normal(0.0, 0.5, size=(B, T, D))
    Y = rng.normal(0.0, 45.0, size=(B, O))
    M = (rng.random((B, O)) > 0.25).astype(np.float64)
    M[:, 0] = 1.0  # ensure non-empty mask

    pred = model.forward(X, training=True)
    loss0, d_pred = masked_residual_loss_and_grad_np(pred, Y, M)
    grads = model.backward(d_pred)

    eps = 1e-5
    overall_max_rel = 0.0
    print(f"Gradient check on NumpyResidualLSTM (loss={loss0:.6f}):")
    for name, arr in model.params.items():
        g_ana = grads[name]
        flat = arr.reshape(-1)
        g_flat = g_ana.reshape(-1)
        # Check up to 32 deterministically spaced indices per tensor (or all if smaller)
        n = len(flat)
        idxs = range(n) if n <= 32 else np.linspace(0, n - 1, 32, dtype=int)
        max_rel = 0.0
        max_abs = 0.0
        for idx in idxs:
            orig = flat[idx]
            flat[idx] = orig + eps
            lp, _ = masked_residual_loss_and_grad_np(model.forward(X, training=False), Y, M)
            flat[idx] = orig - eps
            lm, _ = masked_residual_loss_and_grad_np(model.forward(X, training=False), Y, M)
            flat[idx] = orig
            g_num = (lp - lm) / (2.0 * eps)
            abs_err = abs(float(g_flat[idx]) - float(g_num))
            denom = max(1e-6, abs(float(g_flat[idx])) + abs(float(g_num)))
            rel = abs_err / denom
            if rel > max_rel:
                max_rel = rel
            if abs_err > max_abs:
                max_abs = abs_err
        if max_rel > overall_max_rel:
            overall_max_rel = max_rel
        print(f"  {name:8s}: max_rel_err={max_rel:.3e} (max_abs_err={max_abs:.3e})")

    print(f"Overall max_rel_err={overall_max_rel:.3e}")
    if overall_max_rel >= 1e-4:
        print("FAIL: finite-difference gradient check exceeded 1e-4 threshold", file=sys.stderr)
        return 1
    print("PASS: all 8 parameter tensors verified < 1e-4")
    return 0


def run_lodo(dataset: dict, seed: int, epochs: int, hidden_dim: int, dropout: float):
    samples = dataset.get("samples", [])
    eval_contexts = dataset.get("eval_contexts", {})
    predictions = {}
    fold_stats = []

    for fold_idx, eval_date in enumerate(sorted(eval_contexts.keys())):
        avail = [s for s in samples if s.get("date") != eval_date]
        avail_dates = sorted({s.get("date") for s in avail if s.get("date")})
        if len(avail_dates) >= 3:
            rng = random.Random(seed + fold_idx)
            n_val = max(1, len(avail_dates) // 5)
            val_dates = set(rng.sample(avail_dates, n_val))
            tr_samples = [s for s in avail if s.get("date") not in val_dates]
            va_samples = [s for s in avail if s.get("date") in val_dates]
        else:
            tr_samples = avail
            va_samples = []

        model, stats = train_fresh_model(
            tr_samples, va_samples, seed=seed + fold_idx, epochs=epochs,
            hidden_dim=hidden_dim, dropout=dropout, weight_decay=2e-2,
        )
        predictions[eval_date] = predict_context(model, eval_contexts[eval_date])
        stats["eval_date"] = eval_date
        stats["train_days"] = len({s.get("date") for s in tr_samples})
        stats["val_days"] = len({s.get("date") for s in va_samples})
        fold_stats.append(stats)

    return predictions, fold_stats


def run_locked(dataset: dict, seed: int, epochs: int, hidden_dim: int, dropout: float):
    calib_dates = sorted(set(dataset.get("calib_dates", [])))
    samples = [s for s in dataset.get("samples", []) if s.get("date") in calib_dates]
    eval_contexts = dataset.get("eval_contexts", {})

    if len(calib_dates) >= 4:
        val_date = calib_dates[-1]
        tr_samples = [s for s in samples if s.get("date") != val_date]
        va_samples = [s for s in samples if s.get("date") == val_date]
        use_epochs = epochs
        wd = 2e-2
    else:
        tr_samples = samples
        va_samples = []
        use_epochs = min(epochs, 50)
        wd = 5e-2

    model, stats = train_fresh_model(
        tr_samples, va_samples, seed=seed, epochs=use_epochs,
        hidden_dim=hidden_dim, dropout=dropout, weight_decay=wd,
    )
    stats["calib_dates"] = calib_dates
    predictions = {}
    for eval_date in sorted(eval_contexts.keys()):
        predictions[eval_date] = predict_context(model, eval_contexts[eval_date])
    return predictions, [stats]


def main():
    parser = argparse.ArgumentParser(description="Leak-free offline residual LSTM trainer/evaluator")
    parser.add_argument("--input", help="Path to causal LSTM dataset JSON")
    parser.add_argument("--output", help="Path to write predicted residuals JSON")
    parser.add_argument("--mode", choices=["lodo", "locked"], default="lodo")
    parser.add_argument("--seed", type=int, default=42)
    parser.add_argument("--epochs", type=int, default=80)
    parser.add_argument("--hidden-dim", type=int, default=32)
    parser.add_argument("--dropout", type=float, default=0.20)
    parser.add_argument("--self-test", action="store_true", help="Verify NumPy LSTM BPTT gradients against finite differences")
    args = parser.parse_args()

    if args.self_test:
        sys.exit(run_self_test())

    if not args.input or not args.output:
        parser.error("--input and --output are required unless --self-test is specified")

    with open(args.input, "r", encoding="utf-8") as f:
        dataset = json.load(f)

    if args.mode == "lodo":
        predictions, fold_stats = run_lodo(dataset, args.seed, args.epochs, args.hidden_dim, args.dropout)
    else:
        predictions, fold_stats = run_locked(dataset, args.seed, args.epochs, args.hidden_dim, args.dropout)

    out = {
        "mode": args.mode,
        "backend": "pytorch_lstm" if HAS_TORCH else "numpy_lstm",
        "input_dim": INPUT_DIM,
        "output_dim": OUTPUT_DIM,
        "predictions": predictions,
        "fold_stats": fold_stats,
    }
    with open(args.output, "w", encoding="utf-8") as f:
        json.dump(out, f, indent=2)


if __name__ == "__main__":
    main()
