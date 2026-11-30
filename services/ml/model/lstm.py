import torch
import torch.nn as nn

class ResidualLSTM(nn.Module):
    """
    LSTM Network designed to predict the 'residuals' (errors) of the mathematical
    Stubbington-Padova equations over a 6-hour horizon based on a 2-hour lookback.
    """
    def __init__(self, input_dim=13, hidden_dim=64, num_layers=2, output_dim=72, dropout=0.15):
        super(ResidualLSTM, self).__init__()
        lstm_dropout = dropout if num_layers > 1 else 0.0
        # batch_first=True means inputs are (batch, seq, feature)
        self.lstm = nn.LSTM(
            input_dim,
            hidden_dim,
            num_layers,
            batch_first=True,
            dropout=lstm_dropout,
        )
        self.drop = nn.Dropout(dropout)
        # Fully connected layer to map the final LSTM hidden state to our prediction horizon
        self.fc = nn.Linear(hidden_dim, output_dim)

    def forward(self, x):
        # x shape: (batch, seq_len, input_dim)
        lstm_out, (hn, cn) = self.lstm(x)

        # Extract the hidden state output at the final timestep
        last_out = self.drop(lstm_out[:, -1, :])  # shape: (batch, hidden_dim)

        # Project to output horizon (72 timesteps = 6 hours)
        pred = self.fc(last_out)  # shape: (batch, output_dim)
        return pred
