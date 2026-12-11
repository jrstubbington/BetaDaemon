import React from 'react';
import { X } from 'lucide-react';

interface SimulationSettingsModalProps {
  infusionSite: string;
  modelType: string;
  simulateOnly: boolean;
  manualBolus: number;
  enableLstm: boolean;
  onChange: React.ChangeEventHandler<HTMLInputElement | HTMLSelectElement>;
  onClose: () => void;
  /**
   * Pump-profile bolus increment (provider/pump plan step 2.11) driving the
   * manual-bolus input's step attribute. Defaults to the historical 0.1 U.
   */
  bolusStep?: string;
}

const SimulationSettingsModal: React.FC<SimulationSettingsModalProps> = ({
  infusionSite,
  modelType,
  simulateOnly,
  manualBolus,
  enableLstm,
  onChange,
  onClose,
  bolusStep = '0.1',
}) => (
  <div className="modal-backdrop" onClick={(e) => e.target === e.currentTarget && onClose()}>
    <div className="modal-content" style={{ maxWidth: '480px' }}>
      <div className="modal-header">
        <h2>Simulation Settings</h2>
        <button type="button" onClick={onClose} className="modal-close"><X size={18} /></button>
      </div>

      <div className="controls-form">
        <div className="input-group">
          <label>Infusion Site</label>
          <select name="infusion_site" value={infusionSite} onChange={onChange}>
            <option value="Abdomen">Abdomen</option>
            <option value="Arm">Arm</option>
            <option value="Leg">Leg / Buttocks</option>
          </select>
        </div>
        <div className="input-group">
          <label>Model Selection</label>
          <select name="model_type" value={modelType} onChange={onChange}>
            <option value="stubbington">Stubbington-Padova</option>
            <option value="uva_padova_baseline">UVA/Padova — Dalla Man (2014)</option>
            <option value="hovorka">Hovorka (2004)</option>
          </select>
        </div>
        <div className="input-group" style={{ flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between' }}>
          <label style={{ margin: 0 }}>Manual Simulation Mode</label>
          <input
            type="checkbox"
            name="simulate_only"
            checked={simulateOnly}
            onChange={onChange}
            style={{ width: 'auto' }}
          />
        </div>
        {simulateOnly && (
          <div className="input-group">
            <label style={{ color: 'var(--status-warn)' }}>Manual Insulin (Units)</label>
            <input type="number" name="manual_bolus" value={manualBolus} onChange={onChange} step={bolusStep} style={{ borderColor: 'var(--status-warn-border)' }} />
          </div>
        )}
        <div className="input-group" style={{ flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between' }}>
          <label style={{ margin: 0 }}>Enable LSTM Predictions</label>
          <input
            type="checkbox"
            name="enable_lstm"
            checked={enableLstm}
            onChange={onChange}
            style={{ width: 'auto' }}
          />
        </div>
      </div>

      <div style={{ marginTop: '1.5rem', display: 'flex', justifyContent: 'flex-end' }}>
        <button type="button" className="primary" onClick={onClose}>Done</button>
      </div>
    </div>
  </div>
);

export default SimulationSettingsModal;
