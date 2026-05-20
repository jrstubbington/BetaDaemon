import torch
import torch.nn as nn
import torch.optim as optim

def shape_loss(pred, target):
    mse = nn.MSELoss()(pred, target)
    # Calculate differences between consecutive time steps to represent the "slope"
    pred_diff = pred[:, 1:] - pred[:, :-1]
    target_diff = target[:, 1:] - target[:, :-1]
    diff_loss = nn.MSELoss()(pred_diff, target_diff)
    # Weight the shape matching heavily to force granulation
    return mse + (diff_loss * 10.0)

def train_batch(model, optimizer, samples):
    if not samples or len(samples) < 2:
        return 0.0
        
    criterion = shape_loss
    
    # Pre-process all samples into tensors
    X_all = []
    Y_all = []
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
                step.get('sugars_g', 0.0),
                step.get('fiber_g', 0.0),
                step.get('active_insulin', 0.0),
                step.get('time_sin', 0.0),
                step.get('time_cos', 0.0),
                step.get('time_since_meal', 0.0)
            ])
        X_all.append(hist_seq)
        Y_all.append(targets)
        
    if len(X_all) < 2:
        return 0.0

    X_all = torch.tensor(X_all, dtype=torch.float32)
    Y_all = torch.tensor(Y_all, dtype=torch.float32)
    
    # Shuffle the dataset so the validation set contains a mix of meals and fasting
    indices = torch.randperm(len(X_all))
    X_all = X_all[indices]
    Y_all = Y_all[indices]
    
    # Split into Train (80%) and Validation (20%)
    split_idx = int(len(X_all) * 0.8)
    if split_idx == 0:
        split_idx = 1
    if split_idx == len(X_all):
        split_idx = len(X_all) - 1
        
    X_train, Y_train = X_all[:split_idx], Y_all[:split_idx]
    X_val, Y_val = X_all[split_idx:], Y_all[split_idx:]
    
    # 1. Baseline Evaluation
    model.eval()
    with torch.no_grad():
        base_pred = model(X_val)
        baseline_val_loss = criterion(base_pred, Y_val).item()
        
    import copy
    import os
    best_weights = copy.deepcopy(model.state_dict())
    best_val_loss = baseline_val_loss
    
    # 2. Train on Training Set
    epochs = 100
    for epoch in range(epochs):
        model.train()
        optimizer.zero_grad()
        pred = model(X_train)
        loss = criterion(pred, Y_train)
        loss.backward()
        optimizer.step()
        
        model.eval()
        with torch.no_grad():
            new_pred = model(X_val)
            val_loss = criterion(new_pred, Y_val).item()
            
        if val_loss < best_val_loss:
            best_val_loss = val_loss
            best_weights = copy.deepcopy(model.state_dict())
        
    # 4. Election
    model.load_state_dict(best_weights)
    if best_val_loss < baseline_val_loss:
        print(f"[Trainer] Challenger wins! Val Loss: {baseline_val_loss:.4f} -> {best_val_loss:.4f}")
        try:
            torch.save(model.state_dict(), 'model.pt')
        except Exception as e:
            print(f"Failed to save model: {e}")
        return best_val_loss
    else:
        if not os.path.exists('model.pt'):
            print(f"[Trainer] Model did not beat random baseline, but no model.pt exists. Saving anyway to bootstrap. Val Loss: {baseline_val_loss:.4f}")
            try:
                torch.save(model.state_dict(), 'model.pt')
            except Exception as e:
                pass
            return baseline_val_loss
        else:
            print(f"[Trainer] Champion retained. Val Loss: {baseline_val_loss:.4f} vs New: {best_val_loss:.4f}")
            return baseline_val_loss

