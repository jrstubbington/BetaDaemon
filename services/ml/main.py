import json
import torch
import os
from http.server import BaseHTTPRequestHandler, HTTPServer
from typing import List
from model.lstm import ResidualLSTM
import trainer

# Initialize the model 
# output_dim = 72 (6 hours prediction horizon at 5-min intervals)
# input_dim = 10 (bg_error, carbs, fat, protein, sugars, fiber, active_insulin, time_sin, time_cos, time_since_meal)
model = ResidualLSTM(input_dim=10, hidden_dim=64, num_layers=2, output_dim=72)

if os.path.exists('model.pt'):
    try:
        model.load_state_dict(torch.load('model.pt', map_location=torch.device('cpu')))
        print("Successfully loaded trained weights from model.pt")
    except Exception as e:
        print(f"Warning: Failed to load model.pt: {e}")

# Initialize the optimizer
import torch.optim as optim
optimizer = optim.Adam(model.parameters(), lr=0.001, weight_decay=1e-3)

model.eval()

class RequestHandler(BaseHTTPRequestHandler):
    def _send_response(self, data, status=200):
        self.send_response(status)
        self.send_header('Content-type', 'application/json')
        self.end_headers()
        self.wfile.write(json.dumps(data).encode('utf-8'))

    def do_GET(self):
        if self.path == '/health':
            self._send_response({"status": "healthy"})
        else:
            self._send_response({"error": "Not Found"}, 404)

    def do_POST(self):
        if self.path == '/predict':
            content_length = int(self.headers.get('Content-Length', 0))
            post_data = self.rfile.read(content_length)
            
            try:
                req = json.loads(post_data.decode('utf-8'))
                history = req.get('history', [])
                
                if len(history) != 24:
                    self._send_response({"detail": f"History must contain exactly 24 timesteps, got {len(history)}."}, 400)
                    return
                
                # Convert input payload into a 2D sequence list
                seq = []
                for step in history:
                    # Note: Go struct keys are exported so they might be capitalized or exactly as JSON tagged.
                    # In Go `PredictRequest`, it's marshaled. Let's use the exact keys from the Go struct.
                    seq.append([
                        step.get('bg_error', 0.0),
                        step.get('carbs_g', 0.0),
                        step.get('fat_g', 0.0),
                        step.get('protein_g', 0.0),
                        step.get('sugars_g', 0.0),
                        step.get('fiber_g', 0.0),
                        step.get('active_insulin', 0.0),
                        step.get('time_sin', 0.0),
                        step.get('time_cos', 0.0),
                        step.get('time_since_meal', 0.0)
                    ])
                
                # Reshape into a PyTorch tensor batch of size 1
                # Shape: (1 batch, 24 timesteps, 10 features)
                x = torch.tensor([seq], dtype=torch.float32)
                
                # Run the forward pass without tracking gradients
                with torch.no_grad():
                    pred = model(x) # Shape: (1, 72)
                    
                pred_list = pred[0].tolist()
                self._send_response({"predicted_residuals": pred_list})
                
            except Exception as e:
                self._send_response({"error": str(e)}, 500)
        elif self.path == '/train':
            content_length = int(self.headers.get('Content-Length', 0))
            post_data = self.rfile.read(content_length)
            
            try:
                req = json.loads(post_data.decode('utf-8'))
                samples = req.get('samples', [])
                
                if not samples:
                    self._send_response({"detail": "No samples provided."}, 400)
                    return
                
                loss = trainer.train_batch(model, optimizer, samples)
                self._send_response({"status": "success", "loss": loss})
                
            except Exception as e:
                self._send_response({"error": str(e)}, 500)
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
