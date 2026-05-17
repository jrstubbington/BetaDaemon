import torch
import torch.nn as nn
import torch.optim as optim

def train_batch(model, optimizer, samples):
    if not samples:
        return 0.0
        
    model.train()
    criterion = nn.MSELoss()
    total_loss = 0.0
    
    # samples is a list of dicts: {"history": [[7 features]*24], "target_residuals": [72 floats]}
    epochs = 50
    for epoch in range(epochs):
        epoch_loss = 0.0
        for sample in samples:
            hist_seq_raw = sample.get("history", [])
            targets = sample.get("target_residuals", [])
            
            if len(hist_seq_raw) != 24 or len(targets) != 72:
                continue
                
            hist_seq = []
            for step in hist_seq_raw:
                hist_seq.append([
                    step.get('bg_error', 0.0),
                    step.get('carbs_g', 0.0),
                    step.get('fat_g', 0.0),
                    step.get('protein_g', 0.0),
                    step.get('active_insulin', 0.0),
                    step.get('time_sin', 0.0),
                    step.get('time_cos', 0.0)
                ])
                
            x = torch.tensor([hist_seq], dtype=torch.float32)
            y = torch.tensor([targets], dtype=torch.float32)
            
            optimizer.zero_grad()
            pred = model(x)
            loss = criterion(pred, y)
            loss.backward()
            optimizer.step()
            
            epoch_loss += loss.item()
        
        # We'll use the last epoch's loss for reporting
        total_loss = epoch_loss
        
    avg_loss = total_loss / len(samples)
    model.eval()
    
    # Save model weights
    try:
        torch.save(model.state_dict(), 'model.pt')
    except Exception as e:
        print(f"Failed to save model: {e}")
        
    return avg_loss

