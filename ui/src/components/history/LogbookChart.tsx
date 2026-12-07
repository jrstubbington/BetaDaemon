import { useEffect, useState } from 'react';
import { ComposedChart, Line, XAxis, YAxis, CartesianGrid, Tooltip, ResponsiveContainer, ReferenceLine } from 'recharts';
import { fetchCGM, type CGMPoint } from '../../api';

/** One row of the logbook trajectory overlay chart. */
interface LogbookChartRow {
  time: number;
  predicted: number;
  actual?: number;
}

const LogbookChart = ({ prediction, createdAt }: { prediction: number[]; createdAt: string }) => {
  const [chartData, setChartData] = useState<LogbookChartRow[]>([]);

  useEffect(() => {
    const controller = new AbortController();
    // Build prediction data
    const data: LogbookChartRow[] = prediction.map((bg, i) => ({ time: i * 5, predicted: bg }));

    // Fetch actual CGM
    const dur = prediction.length * 5;
    fetchCGM(createdAt, dur, controller.signal)
      .then((cgm: CGMPoint[]) => {
        if (controller.signal.aborted) return;
        // Merge CGM into nearest 5-min slots
        if (cgm && cgm.length > 0) {
          cgm.forEach((pt) => {
            const slot = Math.round((pt.min ?? Number.NaN) / 5) * 5;
            const idx = data.findIndex(d => d.time === slot);
            if (idx >= 0) {
              data[idx].actual = pt.value;
            }
          });
        }
        setChartData([...data]);
      })
      .catch(() => {
        if (!controller.signal.aborted) {
          setChartData(data);
        }
      });

    return () => {
      controller.abort();
    };
  }, [prediction, createdAt]);

  if (chartData.length === 0) return null;

  return (
    <ResponsiveContainer width="100%" height="100%">
      <ComposedChart data={chartData} margin={{ top: 5, right: 5, left: -25, bottom: 0 }}>
        <CartesianGrid strokeDasharray="3 3" stroke="rgba(255,255,255,0.05)" vertical={false} />
        <XAxis dataKey="time" stroke="var(--text-muted)" tick={{ fontSize: 10 }} tickFormatter={(v: number) => `${v}m`} />
        <YAxis domain={['dataMin - 10', 'dataMax + 10']} stroke="var(--text-muted)" tick={{ fontSize: 10 }} />
        <Tooltip
          contentStyle={{ background: 'var(--bg-darker)', border: '1px solid var(--border-color)', borderRadius: '8px', fontSize: '0.75rem' }}
          formatter={(value: unknown, name: unknown) => [`${Number(value).toFixed(0)} mg/dL`, name === 'predicted' ? 'Predicted' : 'Actual']}
          labelFormatter={(label) => `T+${label} min`}
        />
        <ReferenceLine y={70} stroke="rgba(239,68,68,0.4)" strokeDasharray="3 3" />
        <ReferenceLine y={180} stroke="rgba(250,204,21,0.3)" strokeDasharray="3 3" />
        <Line type="monotone" dataKey="predicted" stroke="var(--accent-cyan)" strokeWidth={1.5} dot={false} isAnimationActive={false} name="predicted" />
        <Line type="monotone" dataKey="actual" stroke="rgba(255,255,255,0.7)" strokeWidth={1.5} strokeDasharray="4 3" dot={false} isAnimationActive={false} name="actual" connectNulls={false} />
      </ComposedChart>
    </ResponsiveContainer>
  );
};

export default LogbookChart;
