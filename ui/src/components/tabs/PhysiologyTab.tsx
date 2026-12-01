import React, { useState, useEffect } from 'react';
import { AlertTriangle, CheckCircle, AlertCircle } from 'lucide-react';
import { fetchPhysiology } from '../../api';

interface ParameterFlag {
  name: string;
  value: number;
  clinicalNorm: number;
  divergence: number;
  severity: string;
  note: string;
}

interface CoherenceData {
  score: number;
  rating: string;
  flags: ParameterFlag[] | null;
  totalDivergence: number;
}

interface PhysiologyData {
  insulin_sensitivity_multiplier: number;
  gastric_emptying_multiplier: number;
  egp_multiplier: number;
  insulin_action_speed_multiplier: number;
  carb_bioavailability_multiplier: number;
  coherence?: CoherenceData;
}

interface PhysiologyTabProps {
  theme: string;
  showNotification: (msg: string, type: 'success' | 'error') => void;
}

// ── Coherence Gauge ─────────────────────────────────────
const CoherenceGauge: React.FC<{ coherence: CoherenceData }> = ({ coherence }) => {
  const score = coherence.score;
  const flags = coherence.flags || [];

  // Color based on rating
  const getColor = () => {
    if (score >= 85) return '#10b981'; // green
    if (score >= 65) return '#f59e0b'; // amber
    if (score >= 40) return '#f97316'; // orange
    return '#ef4444'; // red
  };

  const color = getColor();

  // SVG arc for the gauge
  const radius = 54;
  const circumference = 2 * Math.PI * radius;
  const progress = (score / 100) * circumference;

  return (
    <div style={{ marginBottom: '1.5rem' }}>
      <div className="stat-card" style={{
        background: `linear-gradient(180deg, ${color}15, transparent)`,
        borderColor: `${color}60`,
        textAlign: 'center',
        padding: '1.5rem',
      }}>
        {/* Circular gauge */}
        <div style={{ position: 'relative', width: '130px', height: '130px', margin: '0 auto 1rem' }}>
          <svg width="130" height="130" viewBox="0 0 130 130" style={{ transform: 'rotate(-90deg)' }}>
            {/* Background track */}
            <circle
              cx="65" cy="65" r={radius}
              fill="none"
              stroke="var(--border-color)"
              strokeWidth="8"
              opacity={0.3}
            />
            {/* Progress arc */}
            <circle
              cx="65" cy="65" r={radius}
              fill="none"
              stroke={color}
              strokeWidth="8"
              strokeLinecap="round"
              strokeDasharray={`${progress} ${circumference}`}
              style={{ transition: 'stroke-dasharray 1s ease-out' }}
            />
          </svg>
          <div style={{
            position: 'absolute', top: '50%', left: '50%',
            transform: 'translate(-50%, -50%)',
            textAlign: 'center',
          }}>
            <div style={{ fontSize: '1.8rem', fontWeight: 700, color, fontFamily: 'var(--font-mono)' }}>
              {score.toFixed(0)}
            </div>
            <div style={{ fontSize: '0.7rem', color: 'var(--text-muted)', textTransform: 'uppercase', letterSpacing: '0.05em' }}>
              / 100
            </div>
          </div>
        </div>

        <span className="stat-label" style={{ fontSize: '0.9rem' }}>Model Coherence</span>
        <div style={{
          display: 'inline-flex', alignItems: 'center', gap: '0.4rem',
          marginTop: '0.5rem', padding: '0.25rem 0.75rem',
          borderRadius: '999px',
          background: `${color}20`,
          color,
          fontSize: '0.8rem',
          fontWeight: 600,
        }}>
          {score >= 85 ? <CheckCircle size={14} /> : score >= 40 ? <AlertTriangle size={14} /> : <AlertCircle size={14} />}
          {coherence.rating}
        </div>
      </div>

      {/* Flagged parameters */}
      {flags.length > 0 && (
        <div style={{ marginTop: '1rem', display: 'flex', flexDirection: 'column', gap: '0.5rem' }}>
          {flags.map(flag => (
            <div key={flag.name} style={{
              padding: '0.75rem 1rem',
              borderRadius: '10px',
              background: flag.severity === 'critical'
                ? 'rgba(239, 68, 68, 0.08)'
                : 'rgba(245, 158, 11, 0.08)',
              border: `1px solid ${flag.severity === 'critical' ? 'rgba(239, 68, 68, 0.25)' : 'rgba(245, 158, 11, 0.25)'}`,
              fontSize: '0.82rem',
            }}>
              <div style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', marginBottom: '0.3rem' }}>
                {flag.severity === 'critical'
                  ? <AlertCircle size={14} color="#ef4444" />
                  : <AlertTriangle size={14} color="#f59e0b" />}
                <span style={{
                  fontWeight: 600,
                  color: flag.severity === 'critical' ? '#ef4444' : '#f59e0b',
                  textTransform: 'uppercase',
                  fontSize: '0.7rem',
                  letterSpacing: '0.04em',
                }}>
                  {flag.severity}
                </span>
                <span style={{ color: 'var(--text-main)', fontWeight: 600 }}>{flag.name}</span>
              </div>
              <div style={{ color: 'var(--text-muted)', lineHeight: 1.4 }}>
                {flag.note}
              </div>
            </div>
          ))}
        </div>
      )}
    </div>
  );
};

// ── Main PhysiologyTab ──────────────────────────────────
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

  // Build a set of flagged parameter names for badge highlighting
  const flaggedNames = new Set<string>(
    data?.coherence?.flags?.map(f => f.name) || []
  );
  const getFlagSeverity = (name: string): string | null => {
    const flag = data?.coherence?.flags?.find(f => f.name === name);
    return flag ? flag.severity : null;
  };

  const describeMult = (val: number, lowText: string, highText: string) =>
    val >= 0.98 && val <= 1.02
      ? 'At physiological baseline.'
      : val > 1.02
        ? highText
        : lowText;

  const params = data ? [
    {
      label: 'Insulin Sensitivity Multiplier',
      flagName: 'Insulin Sensitivity',
      value: data.insulin_sensitivity_multiplier,
      desc: describeMult(data.insulin_sensitivity_multiplier, "You are more resistant to insulin than average.", "You are more sensitive to insulin than average."),
      gradient: 'rgba(20, 184, 166, 0.1)',
      borderColor: 'var(--accent-primary)',
    },
    {
      label: 'Gastric Emptying Multiplier',
      flagName: 'Gastric Emptying Rate',
      value: data.gastric_emptying_multiplier,
      desc: describeMult(data.gastric_emptying_multiplier, "Your digestion and carb absorption is slower than average.", "Your digestion and carb absorption is faster than average."),
      gradient: 'rgba(245, 158, 11, 0.1)',
      borderColor: 'var(--accent-secondary)',
    },
    {
      label: 'Endogenous Glucose Prod. (Liver)',
      flagName: 'Endogenous Glucose Prod.',
      value: data.egp_multiplier,
      desc: describeMult(data.egp_multiplier, "Your liver produces less baseline glucose than average.", "Your liver produces more baseline glucose than average."),
      gradient: 'rgba(139, 92, 246, 0.1)',
      borderColor: 'var(--accent-tertiary)',
    },
    {
      label: 'Insulin Action Speed',
      flagName: 'Insulin Action Speed',
      value: data.insulin_action_speed_multiplier || 1.0,
      desc: describeMult(data.insulin_action_speed_multiplier || 1.0, "Your body processes insulin slower than average.", "Your body processes insulin faster than average."),
      gradient: 'rgba(236, 72, 153, 0.1)',
      borderColor: '#ec4899',
    },
    {
      label: 'Carb Bioavailability',
      flagName: 'Carb Bioavailability',
      value: data.carb_bioavailability_multiplier || 1.0,
      desc: describeMult(data.carb_bioavailability_multiplier || 1.0, "Carbs have a weaker glycemic impact than average.", "Carbs have a stronger glycemic impact than average."),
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
          <>
            {/* Coherence gauge at top */}
            {data.coherence && <CoherenceGauge coherence={data.coherence} />}

            <div style={{ display: 'flex', flexDirection: 'column', gap: '1rem' }}>
              {params.map(p => {
                const severity = getFlagSeverity(p.flagName);
                const isFlagged = flaggedNames.has(p.flagName);
                return (
                  <div key={p.label} className="stat-card" style={{
                    background: `linear-gradient(180deg, ${isFlagged
                      ? (severity === 'critical' ? 'rgba(239, 68, 68, 0.1)' : 'rgba(245, 158, 11, 0.1)')
                      : p.gradient}, transparent)`,
                    borderColor: isFlagged
                      ? (severity === 'critical' ? 'rgba(239, 68, 68, 0.4)' : 'rgba(245, 158, 11, 0.4)')
                      : p.borderColor,
                  }}>
                    <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                      <span className="stat-label">{p.label}</span>
                      {isFlagged && (
                        <span style={{
                          fontSize: '0.65rem',
                          fontWeight: 700,
                          textTransform: 'uppercase',
                          letterSpacing: '0.04em',
                          padding: '0.15rem 0.5rem',
                          borderRadius: '999px',
                          background: severity === 'critical' ? 'rgba(239, 68, 68, 0.15)' : 'rgba(245, 158, 11, 0.15)',
                          color: severity === 'critical' ? '#ef4444' : '#f59e0b',
                        }}>
                          {severity === 'critical' ? '⚠ Critical' : '⚠ Warning'}
                        </span>
                      )}
                    </div>
                    <div className="stat-value">{p.value.toFixed(2)}x</div>
                    <div style={{ fontSize: '0.85rem', color: 'var(--text-muted)', marginTop: '0.5rem' }}>{p.desc}</div>
                  </div>
                );
              })}
            </div>
          </>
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
