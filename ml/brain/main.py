from fastapi import FastAPI, HTTPException
from pydantic import BaseModel
import torch
from typing import List
from model.lstm import ResidualLSTM

app = FastAPI(title="BetaDaemon ML Brain - Residual Predictor")

# Initialize the model 
# output_dim = 48 (4 hours prediction horizon at 5-min intervals)
# input_dim = 7 (bg_error, carbs, fat, protein, active_insulin, time_sin, time_cos)
model = ResidualLSTM(input_dim=7, hidden_dim=64, num_layers=2, output_dim=48)
model.eval()

# Expected data structure for a single 5-minute slice
class TimeStep(BaseModel):
    bg_error: float
    carbs_g: float
    fat_g: float
    protein_g: float
    active_insulin: float
    time_sin: float
    time_cos: float

class PredictRequest(BaseModel):
    # We expect exactly 24 timesteps (120 minutes / 5 min intervals)
    history: List[TimeStep]

class PredictResponse(BaseModel):
    # Returns 48 predicted residual errors mapping to the next 4 hours
    predicted_residuals: List[float]

@app.post("/predict", response_model=PredictResponse)
def predict_residuals(req: PredictRequest):
    if len(req.history) != 24:
        raise HTTPException(status_code=400, detail=f"History must contain exactly 24 timesteps, got {len(req.history)}.")
    
    # Convert input payload into a 2D sequence list
    seq = []
    for step in req.history:
        seq.append([
            step.bg_error,
            step.carbs_g,
            step.fat_g,
            step.protein_g,
            step.active_insulin,
            step.time_sin,
            step.time_cos
        ])
    
    # Reshape into a PyTorch tensor batch of size 1
    # Shape: (1 batch, 24 timesteps, 7 features)
    x = torch.tensor([seq], dtype=torch.float32)
    
    # Run the forward pass without tracking gradients
    with torch.no_grad():
        pred = model(x) # Shape: (1, 48)
        
    pred_list = pred[0].tolist()
    return PredictResponse(predicted_residuals=pred_list)

@app.get("/health")
def health():
    return {"status": "healthy"}
