import sqlite3
import torch
import torch.nn as nn
import torch.optim as optim
import time
import threading
import datetime
import math
import os

DB_PATH = '../../data/betadaemon.db'

def get_db_connection():
    try:
        conn = sqlite3.connect(DB_PATH)
        conn.execute("PRAGMA journal_mode=WAL;")
        conn.row_factory = sqlite3.Row
        return conn
    except Exception as e:
        print(f"Failed to connect to db: {e}")
        return None

def fetch_training_data():
    conn = get_db_connection()
    if not conn:
        return []
    
    cur = conn.cursor()
    # Find all bg readings
    cur.execute("SELECT timestamp, value_mgdl FROM bg_readings ORDER BY timestamp ASC")
    readings = cur.fetchall()
    
    if len(readings) < (24 + 72):
        return [] # Not enough data to train

    # For simplicity, we just use the raw BG values as features and targets
    # In a real system, we would perfectly bucket these into 5-minute intervals
    # and join with meals/insulin.
    
    samples = []
    
    # We will just slide a window over the readings (assuming they are roughly 5 mins apart)
    for i in range(0, len(readings) - (24 + 72), 12): # Step by 1 hour (12 readings)
        hist_window = readings[i:i+24]
        target_window = readings[i+24:i+24+72]
        
        if len(hist_window) == 24 and len(target_window) == 72:
            hist_seq = []
            for r in hist_window:
                # Basic feature construction for training: bg, carbs=0, fat=0, prot=0, ins=0, sin, cos
                # We can't perfectly recreate the Go logic here without porting it, but we can learn the baseline BG trend.
                # Go format usually looks like "2026-05-16 22:44:11.365 +0000 UTC"
                # We'll take the first 19 chars for YYYY-MM-DD HH:MM:SS
                try:
                    ts_str = r['timestamp']
                    dt = datetime.datetime.strptime(ts_str[:19], "%Y-%m-%d %H:%M:%S")
                except:
                    # Fallback for ISO format
                    dt = datetime.datetime.fromisoformat(r['timestamp'].replace('Z', '+00:00'))
                hour = dt.hour + dt.minute / 60.0
                time_sin = math.sin(2.0 * math.pi * hour / 24.0)
                time_cos = math.cos(2.0 * math.pi * hour / 24.0)
                hist_seq.append([r['value_mgdl'], 0.0, 0.0, 0.0, 0.0, time_sin, time_cos])
                
            targets = [r['value_mgdl'] for r in target_window]
            samples.append((hist_seq, targets))
            
    conn.close()
    return samples

def train_model(model):
    samples = fetch_training_data()
    if not samples:
        print("Not enough data to train. Waiting for more data...")
        return
        
    print(f"Training on {len(samples)} historical samples...")
    model.train()
    optimizer = optim.Adam(model.parameters(), lr=0.001)
    criterion = nn.MSELoss()
    
    for epoch in range(10): # 10 epochs per training cycle
        total_loss = 0
        for hist_seq, targets in samples:
            x = torch.tensor([hist_seq], dtype=torch.float32)
            y = torch.tensor([targets], dtype=torch.float32)
            
            optimizer.zero_grad()
            pred = model(x)
            loss = criterion(pred, y)
            loss.backward()
            optimizer.step()
            
            total_loss += loss.item()
            
        # print(f"Epoch {epoch+1} loss: {total_loss / len(samples)}")
    
    print("Training cycle complete. Saving model...")
    torch.save(model.state_dict(), 'model.pt')
    model.eval()

def background_loop(model, interval_seconds=3600):
    while True:
        try:
            train_model(model)
        except Exception as e:
            print(f"Training error: {e}")
        time.sleep(interval_seconds)

def start_background_loop(model, interval_seconds=3600):
    # Try loading existing weights if they exist
    if os.path.exists('model.pt'):
        try:
            model.load_state_dict(torch.load('model.pt'))
            print("Loaded existing model weights.")
        except Exception as e:
            print(f"Could not load weights: {e}")

    thread = threading.Thread(target=background_loop, args=(model, interval_seconds), daemon=True)
    thread.start()
    print("Started background continuous learning loop.")
