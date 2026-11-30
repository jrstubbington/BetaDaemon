import React, { useState, useEffect, useCallback } from 'react';
import {
  ComposedChart, Line, XAxis, YAxis, CartesianGrid, Tooltip,
  ResponsiveContainer, ReferenceLine, ReferenceArea
} from 'recharts';
import { RefreshCw, Utensils, Syringe, AlertTriangle, Star, Trash2, Search, StickyNote } from 'lucide-react';
import { fetchCaseStudies, autoDetectCaseStudies, toggleCaseStudyStar, updateCaseStudyNotes, deleteCaseStudy } from '../../api';

interface MealEvent { stepIndex: number; carbsG: number; }
interface BolusEvent { stepIndex: number; units: number; }

interface CaseStudyWindow {
  windowIndex: number;
  label: string;
  contextBGs: number[];
  actualBGs: number[];
  predictions: number[];
  rmse: number;
  clarkeZoneA: number;
  cgegaAccurate: number;
  cgegaBenign: number;
  cgegaHypoAcc: number;
  cgegaEuAcc: number;
  cgegaHyperAcc: number;
  hasMeal: boolean;
  hasCorrection: boolean;
  mealEvents: MealEvent[];
  bolusEvents: BolusEvent[];
  contextMealEvents: MealEvent[];
  contextBolusEvents: BolusEvent[];
  eventTimestamp: string;
  eventType: string;
  starred: boolean;
  notes: string;
  caseStudyId: number;
}

interface CaseStudyResponse {
  modelName: string;
  windows: CaseStudyWindow[];
}

const CaseStudiesTab: React.FC<{ theme: string }> = ({ theme }) => {
  const [data, setData] = useState<CaseStudyResponse | null>(null);
  const [isLoading, setIsLoading] = useState(false);
  const [isDetecting, setIsDetecting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [detectNote, setDetectNote] = useState<string | null>(null);
  const [showStarredOnly, setShowStarredOnly] = useState(false);
  const [autoBasalSim, setAutoBasalSim] = useState(false);

  const loadData = useCallback(async () => {
    setIsLoading(true);
    setError(null);
    try {
      const result = await fetchCaseStudies(autoBasalSim);
      setData(result);
    } catch (e: any) {
      setError(e.message || 'Failed to load case studies');
    } finally {
      setIsLoading(false);
    }
  }, [autoBasalSim]);

  useEffect(() => { loadData(); }, [loadData]);

  const handleAutoDetect = async () => {
    setIsDetecting(true);
    setDetectNote(null);
    try {
      const result = await autoDetectCaseStudies(168);
      if (result.skipped > 0) {
        const firstReason = result.skipped_reasons?.[0] ? ` (${result.skipped_reasons[0]})` : '';
        setDetectNote(`Pinned ${result.pinned} coherent case(s); skipped ${result.skipped} with incomplete sync/bolus data${firstReason}.`);
      } else if (result.pinned > 0) {
        setDetectNote(`Pinned ${result.pinned} coherent case(s).`);
      } else {
        setDetectNote('No new coherent case studies found in the last 7 days.');
      }
      if (result.pinned > 0) {
        await loadData();
      }
    } catch (e: any) {
      setError(e.message || 'Auto-detect failed');
    } finally {
      setIsDetecting(false);
    }
  };

  const handleStar = async (id: number) => {
    await toggleCaseStudyStar(id);
    setData(prev => {
      if (!prev) return prev;
      return {
        ...prev,
        windows: prev.windows.map(w =>
          w.caseStudyId === id ? { ...w, starred: !w.starred } : w
        ),
      };
    });
  };

  const handleDelete = async (id: number) => {
    await deleteCaseStudy(id);
    setData(prev => {
      if (!prev) return prev;
      return { ...prev, windows: prev.windows.filter(w => w.caseStudyId !== id) };
    });
  };

  if (isLoading) {
    return (
      <div style={{ display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', height: '100%', gap: '1.5rem' }}>
        <div className="loader-spinner" />
        <p style={{ color: 'var(--text-muted)', fontFamily: 'var(--font-title)' }}>
          Evaluating pinned case studies with current model...
        </p>
      </div>
    );
  }

  if (error) {
    return (
      <div style={{ display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', height: '100%', gap: '1rem' }}>
        <AlertTriangle size={40} style={{ color: 'var(--accent-secondary)' }} />
        <p style={{ color: 'var(--text-muted)' }}>{error}</p>
        <button className="quick-action-btn" onClick={loadData} style={{ width: 'auto', padding: '0.5rem 1.5rem' }}>
          <RefreshCw size={16} /> Retry
        </button>
      </div>
    );
  }

  const windows = data?.windows || [];
  const displayWindows = showStarredOnly ? windows.filter(w => w.starred) : windows;
  const starredCount = windows.filter(w => w.starred).length;

  // Aggregate stats across ALL windows (not filtered)
  const avgRMSE = windows.length > 0 ? windows.reduce((s, w) => s + w.rmse, 0) / windows.length : 0;
  const avgClarke = windows.length > 0 ? windows.reduce((s, w) => s + w.clarkeZoneA, 0) / windows.length : 0;
  const avgCGEGA = windows.length > 0 ? windows.reduce((s, w) => s + w.cgegaAccurate, 0) / windows.length : 0;

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: '1.5rem', height: '100%', overflow: 'auto' }} className="custom-scroll">
      {/* Header */}
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', flexShrink: 0, flexWrap: 'wrap', gap: '0.75rem' }}>
        <div>
          <h2 style={{ margin: 0, fontFamily: 'var(--font-title)', fontSize: '1.5rem' }}>
            Pinned Case Studies
          </h2>
          <p style={{ margin: '0.25rem 0 0', color: 'var(--text-muted)', fontSize: '0.85rem' }}>
            {data?.modelName || 'Stubbington-Padova'} — {windows.length} pinned events ({starredCount} starred)
          </p>
        </div>
        <div style={{ display: 'flex', gap: '0.5rem', flexWrap: 'wrap' }}>
          <button
            className="quick-action-btn"
            onClick={handleAutoDetect}
            style={{ width: 'auto', padding: '0.5rem 1rem', fontSize: '0.8rem' }}
            disabled={isDetecting}
          >
            <Search size={14} /> {isDetecting ? 'Scanning...' : 'Auto-Detect Cases'}
          </button>
          <button
            className="quick-action-btn"
            onClick={() => setShowStarredOnly(!showStarredOnly)}
            style={{
              width: 'auto', padding: '0.5rem 1rem', fontSize: '0.8rem',
              borderColor: showStarredOnly ? 'rgba(250,204,21,0.6)' : undefined,
              background: showStarredOnly ? 'rgba(250,204,21,0.08)' : undefined,
            }}
          >
            <Star size={14} fill={showStarredOnly ? 'rgba(250,204,21,0.8)' : 'none'} /> {showStarredOnly ? 'Show All' : 'Starred Only'}
          </button>
          <button
            className="quick-action-btn"
            onClick={() => setAutoBasalSim(!autoBasalSim)}
            title="Toggle simulated closed-loop virtual auto-basal modulation vs. pure open-loop physics"
            style={{
              width: 'auto', padding: '0.5rem 1rem', fontSize: '0.8rem',
              borderColor: autoBasalSim ? 'rgba(56,189,248,0.65)' : undefined,
              background: autoBasalSim ? 'rgba(56,189,248,0.12)' : undefined,
              color: autoBasalSim ? '#38bdf8' : undefined,
            }}
          >
            Auto-Basal Sim: {autoBasalSim ? 'ON' : 'OFF'}
          </button>
          <button
            className="quick-action-btn"
            onClick={loadData}
            style={{ width: 'auto', padding: '0.5rem 1rem', fontSize: '0.8rem' }}
            disabled={isLoading}
          >
            <RefreshCw size={14} /> Re-evaluate
          </button>
        </div>
      </div>

      {/* Auto-detect coherence summary note */}
      {detectNote && (
        <div
          className="glass-panel"
          style={{
            padding: '0.65rem 1rem',
            fontSize: '0.82rem',
            color: 'var(--text-main)',
            display: 'flex',
            justifyContent: 'space-between',
            alignItems: 'center',
            gap: '0.75rem',
            borderColor: 'rgba(20, 184, 166, 0.35)',
          }}
        >
          <span>{detectNote}</span>
          <button
            onClick={() => setDetectNote(null)}
            style={{ background: 'transparent', border: 'none', color: 'var(--text-muted)', cursor: 'pointer', fontSize: '0.8rem' }}
          >
            Dismiss
          </button>
        </div>
      )}

      {/* Aggregate Stats */}
      {windows.length > 0 && (
        <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(140px, 1fr))', gap: '0.75rem', flexShrink: 0 }}>
          <div className="glass-panel" style={{ padding: '1rem', textAlign: 'center' }}>
            <div style={{ fontSize: '0.7rem', color: 'var(--text-muted)', textTransform: 'uppercase', letterSpacing: '0.08em', fontWeight: 700 }}>Avg RMSE</div>
            <div style={{ fontSize: '1.6rem', fontWeight: 800, fontFamily: 'var(--font-title)', color: avgRMSE < 20 ? '#34d399' : avgRMSE < 35 ? '#f59e0b' : '#ef4444' }}>
              {avgRMSE.toFixed(1)}
            </div>
            <div style={{ fontSize: '0.7rem', color: 'var(--text-muted)' }}>mg/dL</div>
          </div>
          <div className="glass-panel" style={{ padding: '1rem', textAlign: 'center' }}>
            <div style={{ fontSize: '0.7rem', color: 'var(--text-muted)', textTransform: 'uppercase', letterSpacing: '0.08em', fontWeight: 700 }}>Clarke Zone A</div>
            <div style={{ fontSize: '1.6rem', fontWeight: 800, fontFamily: 'var(--font-title)', color: avgClarke > 85 ? '#34d399' : avgClarke > 70 ? '#f59e0b' : '#ef4444' }}>
              {avgClarke.toFixed(0)}%
            </div>
          </div>
          <div className="glass-panel" style={{ padding: '1rem', textAlign: 'center' }}>
            <div style={{ fontSize: '0.7rem', color: 'var(--text-muted)', textTransform: 'uppercase', letterSpacing: '0.08em', fontWeight: 700 }}>CG-EGA Accurate</div>
            <div style={{ fontSize: '1.6rem', fontWeight: 800, fontFamily: 'var(--font-title)', color: avgCGEGA > 80 ? '#34d399' : avgCGEGA > 60 ? '#f59e0b' : '#ef4444' }}>
              {avgCGEGA.toFixed(0)}%
            </div>
          </div>
          <div className="glass-panel" style={{ padding: '1rem', textAlign: 'center' }}>
            <div style={{ fontSize: '0.7rem', color: 'var(--text-muted)', textTransform: 'uppercase', letterSpacing: '0.08em', fontWeight: 700 }}>Pinned Cases</div>
            <div style={{ fontSize: '1.6rem', fontWeight: 800, fontFamily: 'var(--font-title)' }}>
              {windows.length}
            </div>
          </div>
          <div className="glass-panel" style={{ padding: '1rem', textAlign: 'center' }}>
            <div style={{ fontSize: '0.7rem', color: 'var(--text-muted)', textTransform: 'uppercase', letterSpacing: '0.08em', fontWeight: 700 }}>⭐ For Paper</div>
            <div style={{ fontSize: '1.6rem', fontWeight: 800, fontFamily: 'var(--font-title)', color: 'rgba(250,204,21,0.9)' }}>
              {starredCount}
            </div>
          </div>
        </div>
      )}

      {/* Empty state */}
      {windows.length === 0 && (
        <div style={{ display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', flex: 1, gap: '1rem' }}>
          <p style={{ color: 'var(--text-muted)', fontSize: '1rem' }}>No pinned case studies yet.</p>
          <p style={{ color: 'var(--text-muted)', fontSize: '0.85rem', maxWidth: 400, textAlign: 'center' }}>
            Click "Auto-Detect Cases" to scan your history for meals, corrections, and hypo episodes.
          </p>
          <button className="quick-action-btn" onClick={handleAutoDetect} style={{ width: 'auto', padding: '0.75rem 1.5rem' }} disabled={isDetecting}>
            <Search size={16} /> {isDetecting ? 'Scanning...' : 'Auto-Detect Cases'}
          </button>
        </div>
      )}

      {/* Case Study Cards */}
      <div style={{ display: 'flex', flexDirection: 'column', gap: '1.25rem' }}>
        {displayWindows.map((win) => (
          <CaseStudyCard key={win.caseStudyId} window={win} theme={theme} onStar={handleStar} onDelete={handleDelete} />
        ))}
      </div>
    </div>
  );
};

const CaseStudyCard: React.FC<{
  window: CaseStudyWindow;
  theme: string;
  onStar: (id: number) => void;
  onDelete: (id: number) => void;
}> = ({ window: win, theme, onStar, onDelete }) => {
  const [showNotes, setShowNotes] = useState(false);
  const [notes, setNotes] = useState(win.notes || '');
  const [saving, setSaving] = useState(false);

  const handleSaveNotes = async () => {
    setSaving(true);
    await updateCaseStudyNotes(win.caseStudyId, notes);
    setSaving(false);
    setShowNotes(false);
  };

  const chartData = React.useMemo(() => {
    const data: any[] = [];
    win.contextBGs.forEach((bg, i) => {
      const timeMin = (i - win.contextBGs.length) * 5;
      data.push({ time: timeMin, timeLabel: `${timeMin}`, contextBG: bg > 0 ? bg : undefined });
    });
    const maxLen = Math.max(win.actualBGs.length, win.predictions.length);
    for (let i = 0; i < maxLen; i++) {
      const timeMin = i * 5;
      data.push({
        time: timeMin, timeLabel: `+${timeMin}`,
        actualBG: win.actualBGs[i] > 0 ? win.actualBGs[i] : undefined,
        predictedBG: win.predictions[i] > 0 ? win.predictions[i] : undefined,
      });
    }
    return data;
  }, [win]);

  const mealMarkers = [
    ...(win.contextMealEvents || []).map(e => ({ time: e.stepIndex * 5, label: `${e.carbsG.toFixed(0)}g`, carbsG: e.carbsG })),
    ...(win.mealEvents || []).map(e => ({ time: e.stepIndex * 5, label: `${e.carbsG.toFixed(0)}g`, carbsG: e.carbsG }))
  ];
  const bolusMarkers = [
    ...(win.contextBolusEvents || []).map(e => ({ time: e.stepIndex * 5, label: `${e.units.toFixed(1)}U`, units: e.units })),
    ...(win.bolusEvents || []).map(e => ({ time: e.stepIndex * 5, label: `${e.units.toFixed(1)}U`, units: e.units }))
  ];

  const getTypeColor = () => {
    switch (win.eventType) {
      case 'meal': return 'rgba(45, 212, 191, 0.8)';
      case 'correction': return 'rgba(245, 158, 11, 0.8)';
      case 'hypo': return 'rgba(239, 68, 68, 0.8)';
      default: return 'rgba(139, 92, 246, 0.8)';
    }
  };

  const getRMSEColor = (rmse: number) => {
    if (rmse < 20) return '#34d399';
    if (rmse < 35) return '#f59e0b';
    return '#ef4444';
  };

  const formatTimestamp = (ts: string) => {
    try {
      const d = new Date(ts);
      return d.toLocaleDateString([], { month: 'short', day: 'numeric' }) + ' ' +
             d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
    } catch { return ts; }
  };

  return (
    <div className="glass-panel" style={{ padding: '1.25rem', borderColor: win.starred ? 'rgba(250,204,21,0.3)' : undefined }}>
      {/* Header row */}
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start', marginBottom: '0.75rem', flexWrap: 'wrap', gap: '0.5rem' }}>
        <div style={{ display: 'flex', alignItems: 'center', gap: '0.75rem', flexWrap: 'wrap' }}>
          <span style={{
            padding: '0.25rem 0.75rem', borderRadius: '20px', fontSize: '0.75rem',
            fontWeight: 700, background: getTypeColor(), color: '#fff',
          }}>
            {win.eventType?.toUpperCase() || 'EVENT'}
          </span>
          <span style={{ fontSize: '0.85rem', fontWeight: 700, color: 'var(--text-main)' }}>
            {win.label}
          </span>
          <span style={{ fontSize: '0.75rem', color: 'var(--text-muted)' }}>
            {formatTimestamp(win.eventTimestamp)}
          </span>
          {win.hasMeal && (
            <span style={{ display: 'flex', alignItems: 'center', gap: '0.3rem', fontSize: '0.75rem', color: 'var(--text-muted)' }}>
              <Utensils size={12} /> {win.mealEvents?.reduce((s, e) => s + e.carbsG, 0).toFixed(0)}g
            </span>
          )}
          {win.hasCorrection && (
            <span style={{ display: 'flex', alignItems: 'center', gap: '0.3rem', fontSize: '0.75rem', color: 'var(--text-muted)' }}>
              <Syringe size={12} /> {win.bolusEvents?.reduce((s, e) => s + e.units, 0).toFixed(1)}U
            </span>
          )}
        </div>
        <div style={{ display: 'flex', alignItems: 'center', gap: '0.75rem' }}>
          <div style={{ display: 'flex', gap: '1rem', fontSize: '0.75rem', fontWeight: 700 }}>
            <span>RMSE: <span style={{ color: getRMSEColor(win.rmse), fontSize: '0.9rem' }}>{win.rmse.toFixed(1)}</span></span>
            <span style={{ color: 'var(--text-muted)' }}>Clarke A: {win.clarkeZoneA.toFixed(0)}%</span>
            <span style={{ color: 'var(--text-muted)' }}>CG-EGA: {win.cgegaAccurate.toFixed(0)}%</span>
          </div>
          <button onClick={() => setShowNotes(!showNotes)} style={{ background: 'none', border: 'none', cursor: 'pointer', color: notes ? 'var(--accent-primary)' : 'var(--text-muted)', padding: '4px' }} title="Notes">
            <StickyNote size={16} />
          </button>
          <button onClick={() => onStar(win.caseStudyId)} style={{ background: 'none', border: 'none', cursor: 'pointer', color: win.starred ? 'rgba(250,204,21,0.9)' : 'var(--text-muted)', padding: '4px' }} title={win.starred ? 'Unstar' : 'Star for paper'}>
            <Star size={16} fill={win.starred ? 'rgba(250,204,21,0.9)' : 'none'} />
          </button>
          <button onClick={() => onDelete(win.caseStudyId)} style={{ background: 'none', border: 'none', cursor: 'pointer', color: 'var(--text-muted)', padding: '4px', opacity: 0.5 }} title="Delete">
            <Trash2 size={14} />
          </button>
        </div>
      </div>

      {/* Notes editor */}
      {showNotes && (
        <div style={{ marginBottom: '0.75rem', display: 'flex', gap: '0.5rem', alignItems: 'flex-start' }}>
          <textarea
            value={notes}
            onChange={e => setNotes(e.target.value)}
            placeholder="Add notes about this case study..."
            style={{
              flex: 1, padding: '0.5rem 0.75rem', borderRadius: '8px', fontSize: '0.8rem',
              border: '1px solid var(--border-color)', background: 'rgba(0,0,0,0.15)',
              color: 'var(--text-main)', resize: 'vertical', minHeight: '2.5rem', fontFamily: 'inherit',
            }}
          />
          <button onClick={handleSaveNotes} disabled={saving} style={{
            padding: '0.5rem 1rem', borderRadius: '8px', border: '1px solid var(--accent-primary)',
            background: 'rgba(20,184,166,0.1)', color: 'var(--accent-primary)', fontSize: '0.8rem',
            fontWeight: 600, cursor: 'pointer',
          }}>
            {saving ? '...' : 'Save'}
          </button>
        </div>
      )}

      {/* Chart */}
      <div style={{ height: 220, width: '100%' }}>
        <ResponsiveContainer width="100%" height="100%">
          <ComposedChart data={chartData} margin={{ top: 10, right: 10, left: -20, bottom: 0 }}>
            <CartesianGrid strokeDasharray="3 3" vertical={false} stroke={theme === 'dark' ? 'rgba(255,255,255,0.04)' : 'rgba(0,0,0,0.04)'} />
            <XAxis dataKey="time" stroke="var(--text-muted)" fontSize={10}
              tickFormatter={(v: number) => v === 0 ? 'T₀' : v < 0 ? `${v}m` : `+${v}m`} minTickGap={30} />
            <YAxis domain={[40, 300]} stroke="var(--text-muted)" fontSize={10} />
            <Tooltip
              contentStyle={{
                background: theme === 'dark' ? 'rgba(15, 23, 42, 0.95)' : 'rgba(255, 255, 255, 0.95)',
                borderRadius: '10px', border: '1px solid var(--border-color)',
                backdropFilter: 'blur(8px)', fontSize: '0.8rem',
              }}
            />
            <ReferenceArea y1={70} y2={180} fill={theme === 'dark' ? 'rgba(52,211,153,0.03)' : 'rgba(52,211,153,0.05)'} />
            <ReferenceLine y={180} stroke="rgba(250,204,21,0.3)" strokeDasharray="6 4" />
            <ReferenceLine y={70} stroke="rgba(239,68,68,0.3)" strokeDasharray="6 4" />
            <ReferenceLine x={0} stroke="rgba(255,255,255,0.15)" strokeDasharray="4 4" />
            <ReferenceLine x={5} stroke={getTypeColor()} strokeDasharray="2 2"
              label={{ value: '▼ EVENT', position: 'top', fontSize: 9, fill: getTypeColor() }} />

            <Line type="monotone" dataKey="contextBG"
              stroke={theme === 'dark' ? 'rgba(148,163,184,0.4)' : 'rgba(100,116,139,0.4)'}
              strokeWidth={1.5} dot={false} connectNulls isAnimationActive={false} name="contextBG" />
            <Line type="monotone" dataKey="actualBG"
              stroke={theme === 'dark' ? 'rgba(255,255,255,0.85)' : 'rgba(15,23,42,0.85)'}
              strokeWidth={2} dot={{ r: 1, fill: theme === 'dark' ? 'rgba(255,255,255,0.6)' : 'rgba(15,23,42,0.6)' }}
              connectNulls isAnimationActive={false} name="actualBG" />
            <Line type="monotone" dataKey="predictedBG" stroke="var(--accent-cyan)" strokeWidth={2.5}
              dot={false} connectNulls isAnimationActive={false} name="predictedBG"
              filter="drop-shadow(0 0 4px var(--glow-cyan))" />

            {Array.from(new Set([...mealMarkers.map(m => m.time), ...bolusMarkers.map(b => b.time)])).map((time, i) => {
              const meals = mealMarkers.filter(m => m.time === time);
              const boluses = bolusMarkers.filter(b => b.time === time);
              
              let text = '';
              if (meals.length > 0) text += `🍽 ${meals.reduce((sum, m) => sum + m.carbsG, 0).toFixed(0)}g `;
              if (boluses.length > 0) text += `💉 ${boluses.reduce((sum, b) => sum + b.units, 0).toFixed(1)}U`;
              
              // Determine color based on what's present
              const color = meals.length > 0 && boluses.length > 0 ? 'rgba(255, 255, 255, 0.8)' : 
                            meals.length > 0 ? 'rgba(45,212,191,0.8)' : 'rgba(251,191,36,0.8)';
                            
              // Alternate vertical positions to reduce crowding for adjacent events
              const position = i % 3 === 0 ? 'top' : i % 3 === 1 ? 'insideTop' : 'insideTopLeft';

              return (
                <ReferenceLine 
                  key={`event-line-${i}`} 
                  x={time} 
                  stroke={color} 
                  strokeOpacity={0.4}
                  strokeDasharray="3 3"
                  label={{ value: text.trim(), position: position, fontSize: 9, fill: color }} 
                />
              );
            })}
          </ComposedChart>
        </ResponsiveContainer>
      </div>

      {/* Per-zone CG-EGA breakdown */}
      <div style={{ display: 'flex', gap: '1.5rem', marginTop: '0.75rem', fontSize: '0.72rem', color: 'var(--text-muted)', fontWeight: 600, flexWrap: 'wrap' }}>
        <span>Hypo Acc: <span style={{ color: win.cgegaHypoAcc > 70 ? '#34d399' : '#ef4444' }}>{win.cgegaHypoAcc > 0 ? `${win.cgegaHypoAcc.toFixed(0)}%` : 'N/A'}</span></span>
        <span>Euglycemic Acc: <span style={{ color: win.cgegaEuAcc > 70 ? '#34d399' : '#f59e0b' }}>{win.cgegaEuAcc > 0 ? `${win.cgegaEuAcc.toFixed(0)}%` : 'N/A'}</span></span>
        <span>Hyper Acc: <span style={{ color: win.cgegaHyperAcc > 70 ? '#34d399' : '#f59e0b' }}>{win.cgegaHyperAcc > 0 ? `${win.cgegaHyperAcc.toFixed(0)}%` : 'N/A'}</span></span>
        <span>Benign: <span style={{ color: 'var(--text-main)' }}>{win.cgegaBenign.toFixed(0)}%</span></span>
      </div>
    </div>
  );
};

export default CaseStudiesTab;
