from datetime import datetime, timezone
import json
import os
import threading

import torch
import torch.optim as optim
from http.server import BaseHTTPRequestHandler, HTTPServer
from typing import Any, Optional

from fastapi import Body, FastAPI
from fastapi.responses import JSONResponse

from features import INPUT_DIM, OUTPUT_DIM, extract_sequence
from model.lstm import ResidualLSTM
import trainer

# Checkpoint path: honor MODEL_DIR (set to /models in the Dockerfile and
# /data/models by compose/k8s so weights survive container restarts) while
# preserving the historical relative model.pt behavior when MODEL_DIR is unset.
MODEL_DIR = os.environ.get("MODEL_DIR", ".")
MODEL_PATH = os.path.join(MODEL_DIR, "model.pt")

# Serialize access to shared PyTorch model/optimizer state across FastAPI's
# worker thread pool so /train never mutates weights or model.training while
# /predict is running inference. Keep _status_lock separate and microsecond-short
# so /health and /status never block behind training.
model_lock = threading.Lock()
_status_lock = threading.Lock()

# Initialize the model
# output_dim = 72 (6 hours prediction horizon at 5-min intervals)
# input_dim = 13 (scaled ODE residual, macros, insulin, clock, tsm, symp_sigma, symp_tolerance, hours_since_dose)
model = ResidualLSTM(input_dim=INPUT_DIM, hidden_dim=64, num_layers=2, output_dim=OUTPUT_DIM)

model_loaded: bool = False
last_trained_at: Optional[str] = None

if os.path.exists(MODEL_PATH):
    try:
        model.load_state_dict(
            torch.load(MODEL_PATH, map_location=torch.device('cpu'), weights_only=True)
        )
        model_loaded = True
        print(f"Successfully loaded trained weights from {MODEL_PATH}")
    except Exception as e:
        print(f"Warning: Failed to load {MODEL_PATH} (fresh weights will be used): {e}")

# Initialize the optimizer
optimizer = optim.AdamW(model.parameters(), lr=0.001, weight_decay=1e-2)

model.eval()

# ---------------------------------------------------------------------------
# Shared request handlers. Both the ASGI app below (used by the Dockerfile
# CMD `uvicorn main:app`) and the stdlib HTTPServer path delegate here so the
# request/response JSON contracts stay identical.
# ---------------------------------------------------------------------------

def handle_predict(request):
    try:
        history = request.get('history', [])

        if len(history) != 24:
            return {"detail": f"History must contain exactly 24 timesteps, got {len(history)}."}, 400

        # Convert input payload into a 2D sequence list
        seq = extract_sequence(history)

        # Reshape into a PyTorch tensor batch of size 1
        # Shape: (1 batch, 24 timesteps, 13 features)
        x = torch.tensor([seq], dtype=torch.float32)

        # Run the forward pass without tracking gradients under model_lock
        with model_lock:
            model.eval()
            with torch.no_grad():
                pred = model(x)  # Shape: (1, 72)

        return {"predicted_residuals": pred[0].tolist()}, 200
    except Exception as e:
        return {"error": str(e)}, 500


def _utc_iso_from_epoch(ts: float) -> str:
    return datetime.fromtimestamp(ts, tz=timezone.utc).isoformat().replace("+00:00", "Z")


def get_status_payload() -> dict:
    with _status_lock:
        loaded = bool(model_loaded)
        trained_at = last_trained_at

    checkpoint_exists = os.path.isfile(MODEL_PATH)
    checkpoint_updated_at: Optional[str] = None
    if checkpoint_exists:
        try:
            checkpoint_updated_at = _utc_iso_from_epoch(os.path.getmtime(MODEL_PATH))
        except OSError:
            checkpoint_updated_at = None
    return {
        "status": "healthy",
        "model_loaded": loaded,
        "checkpoint_exists": checkpoint_exists,
        "checkpoint_path": MODEL_PATH,
        "model_dir": os.path.dirname(MODEL_PATH) or ".",
        "checkpoint_updated_at": checkpoint_updated_at,
        "last_trained_at": trained_at,
    }


def handle_train(request):
    global model_loaded, last_trained_at
    try:
        samples = request.get('samples', [])

        if not samples:
            return {"detail": "No samples provided."}, 400

        with model_lock:
            loss = trainer.train_batch(model, optimizer, samples, model_path=MODEL_PATH)

        trained_at = datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")
        with _status_lock:
            model_loaded = True
            last_trained_at = trained_at
        return {"status": "success", "loss": loss}, 200
    except Exception as e:
        return {"error": str(e)}, 500


# ---------------------------------------------------------------------------
# ASGI entrypoint (container CMD: uvicorn main:app --host 0.0.0.0 --port 8000).
# ---------------------------------------------------------------------------

app = FastAPI()


@app.get("/health")
def asgi_health():
    return get_status_payload()


@app.get("/status")
def asgi_status():
    return get_status_payload()


@app.post("/predict")
def asgi_predict(request: Any = Body(...)):
    payload, status = handle_predict(request)
    if status == 200:
        return payload
    return JSONResponse(status_code=status, content=payload)


@app.post("/train")
def asgi_train(request: Any = Body(...)):
    payload, status = handle_train(request)
    if status == 200:
        return payload
    return JSONResponse(status_code=status, content=payload)


# ---------------------------------------------------------------------------
# Standard-library HTTP server (kept for `python main.py` local runs).
# ---------------------------------------------------------------------------

class RequestHandler(BaseHTTPRequestHandler):
    def _send_response(self, data, status=200):
        self.send_response(status)
        self.send_header('Content-type', 'application/json')
        self.end_headers()
        self.wfile.write(json.dumps(data).encode('utf-8'))

    def do_GET(self):
        if self.path in ('/health', '/status'):
            self._send_response(get_status_payload())
        else:
            self._send_response({"error": "Not Found"}, 404)

    def do_POST(self):
        if self.path in ('/predict', '/train'):
            content_length = int(self.headers.get('Content-Length', 0))
            post_data = self.rfile.read(content_length)

            try:
                req = json.loads(post_data.decode('utf-8'))
            except Exception as e:
                self._send_response({"error": str(e)}, 500)
                return

            if self.path == '/predict':
                payload, status = handle_predict(req)
            else:
                payload, status = handle_train(req)
            self._send_response(payload, status)
        else:
            self._send_response({"error": "Not Found"}, 404)

def run(server_class=HTTPServer, handler_class=RequestHandler, port=8000):
    server_address = ('', port)
    httpd = server_class(server_address, handler_class)
    print(f"BetaDaemon ML Service starting on port {port} (Standard HTTP + PyTorch)")
    try:
        httpd.serve_forever()
    except KeyboardInterrupt:
        pass
    httpd.server_close()

if __name__ == "__main__":
    run()
