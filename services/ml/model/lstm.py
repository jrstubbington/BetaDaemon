import torch
import torch.nn as nn

class ResidualLSTM(nn.Module):
    """
    LSTM Network designed to predict the 'residuals' (errors) of the mathematical
    Hovorka equations over a 4-hour horizon based on a 2-hour historical lookback.
    """
    def __init__(self, input_dim=7, hidden_dim=64, num_layers=2, output_dim=48):
        super(ResidualLSTM, self).__init__()
        # batch_first=True means inputs are (batch, seq, feature)
        self.lstm = nn.LSTM(input_dim, hidden_dim, num_layers, batch_first=True)
        # Fully connected layer to map the final LSTM hidden state to our prediction horizon
        self.fc = nn.Linear(hidden_dim, output_dim)
        
    def forward(self, x):
        # x shape: (batch, seq_len, input_dim)
        lstm_out, (hn, cn) = self.lstm(x)
        
        # We extract the hidden state output at the final timestep
        last_out = lstm_out[:, -1, :] # shape: (batch, hidden_dim)
        
        # Project it to our output horizon (48 timesteps = 4 hours)
        pred = self.fc(last_out)      # shape: (batch, output_dim)
        return pred
