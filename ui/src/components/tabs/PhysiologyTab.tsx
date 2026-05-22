import React, { useState, useEffect } from 'react';
import { fetchPhysiology } from '../../api';

interface PhysiologyData {
  insulin_sensitivity_multiplier: number;
  gastric_emptying_multiplier: number;
  egp_multiplier: number;
  insulin_action_speed_multiplier: number;
  carb_bioavailability_multiplier: number;
}

interface PhysiologyTabProps {
  theme: string;
  showNotification: (msg: string, type: 'success' | 'error') => void;
}

const PhysiologyTab: React.FC<PhysiologyTabProps> = ({ showNotification }) => {
  const [data, setData] = useState<PhysiologyData | null>(null);
  const [isLoading, setIsLoading] = useState(true);

  useEffect(() => {
    const load = async () => {
      try {
        const res = await fetchPhysiology();
        setData(res);
      } catch {
        showNotification('Failed to load physiology', 'error');
      } finally {
        setIsLoading(false);
      }
    };
    load();
  }, []);

  const params = data ? [
    {
      label: 'Insulin Sensitivity Multiplier',
      value: data.insulin_sensitivity_multiplier,
      desc: data.insulin_sensitivity_multiplier > 1.0 ? "You are more sensitive to insulin than average." : "You are more resistant to insulin than average.",
      gradient: 'rgba(20, 184, 166, 0.1)',
      borderColor: 'var(--accent-primary)',
    },
    {
      label: 'Gastric Emptying Multiplier',
      value: data.gastric_emptying_multiplier,
      desc: data.gastric_emptying_multiplier > 1.0 ? "Your digestion and carb absorption is faster than average." : "Your digestion and carb absorption is slower than average.",
      gradient: 'rgba(245, 158, 11, 0.1)',
      borderColor: 'var(--accent-secondary)',
    },
    {
      label: 'Endogenous Glucose Prod. (Liver)',
      value: data.egp_multiplier,
      desc: data.egp_multiplier > 1.0 ? "Your liver produces more baseline glucose than average." : "Your liver produces less baseline glucose than average.",
      gradient: 'rgba(139, 92, 246, 0.1)',
      borderColor: 'var(--accent-tertiary)',
    },
    {
      label: 'Insulin Action Speed',
      value: data.insulin_action_speed_multiplier || 1.0,
      desc: (data.insulin_action_speed_multiplier || 1.0) > 1.0 ? "Your body processes insulin faster than average." : "Your body processes insulin slower than average.",
      gradient: 'rgba(236, 72, 153, 0.1)',
      borderColor: '#ec4899',
    },
    {
      label: 'Carb Bioavailability',
      value: data.carb_bioavailability_multiplier || 1.0,
      desc: (data.carb_bioavailability_multiplier || 1.0) > 1.0 ? "Carbs have a stronger glycemic impact than average." : "Carbs have a weaker glycemic impact than average.",
      gradient: 'rgba(16, 185, 129, 0.1)',
      borderColor: '#10b981',
    },
  ] : [];

  return (
    <>
      {/* Sidebar */}
      <div className="controls-form" data-slot="sidebar">
        <h3 style={{ fontSize: '1.2rem', marginBottom: '1rem', color: 'var(--text-main)', fontFamily: 'var(--font-title)' }}>Physiological Profile</h3>
        <p style={{ color: 'var(--text-muted)', marginBottom: '1.5rem', lineHeight: 1.5 }}>
          Your unique physiological parameters, derived via System Identification over the last 7 days of your actual CGM data. These multipliers modify the baseline UVA/Padova model to exactly match your metabolism.
        </p>

        {isLoading || !data ? (
          <div style={{ padding: '2rem', textAlign: 'center', color: 'var(--text-muted)' }}>Loading...</div>
        ) : (
          <div style={{ display: 'flex', flexDirection: 'column', gap: '1rem' }}>
            {params.map(p => (
              <div key={p.label} className="stat-card" style={{ background: `linear-gradient(180deg, ${p.gradient}, transparent)`, borderColor: p.borderColor }}>
                <span className="stat-label">{p.label}</span>
                <div className="stat-value">{p.value.toFixed(2)}x</div>
                <div style={{ fontSize: '0.85rem', color: 'var(--text-muted)', marginTop: '0.5rem' }}>{p.desc}</div>
              </div>
            ))}
          </div>
        )}
      </div>

      {/* Main panel placeholder */}
      <div data-slot="main" style={{ display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', height: '100%', color: 'var(--text-muted)' }}>
        <h2 style={{ fontFamily: 'var(--font-title)', color: 'var(--text-main)' }}>Physiological Profile</h2>
        <p>Your personalized metabolic parameters are displayed in the sidebar.</p>
      </div>
    </>
  );
};

export default PhysiologyTab;
