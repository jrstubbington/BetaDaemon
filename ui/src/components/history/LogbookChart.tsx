import { useEffect, useMemo, useState } from 'react';
import {
  ComposedChart,
  Line,
  XAxis,
  YAxis,
  CartesianGrid,
  Tooltip,
  ResponsiveContainer,
  ReferenceLine,
  ReferenceArea,
} from 'recharts';
import { fetchCGM, type CGMPoint, type LogbookBolusEvent } from '../../api';
import {
  buildLogbookChartSeries,
  computeLogbookXTicks,
  computeLogbookYAxis,
  formatShortBolusMarker,
} from './logbookHelpers';

interface LogbookChartProps {
  prediction: number[];
  createdAt: string;
  boluses?: LogbookBolusEvent[];
}

const LogbookChart = ({ prediction, createdAt, boluses }: LogbookChartProps) => {
  const [bgPoints, setBgPoints] = useState<CGMPoint[]>([]);

  useEffect(() => {
    const controller = new AbortController();
    const dur = Math.max(60, (prediction.length - 1) * 5);
    fetchCGM(createdAt, dur, controller.signal)
      .then((pts: CGMPoint[]) => {
        if (!controller.signal.aborted) {
          setBgPoints(Array.isArray(pts) ? pts : []);
        }
      })
      .catch(() => {
        if (!controller.signal.aborted) {
          setBgPoints([]);
        }
      });

    return () => {
      controller.abort();
    };
  }, [prediction.length, createdAt]);

  const maxTime = useMemo(
    () => Math.max(0, (prediction.length - 1) * 5),
    [prediction.length]
  );

  const chartData = useMemo(
    () => buildLogbookChartSeries(prediction, bgPoints),
    [prediction, bgPoints]
  );

  const yAxis = useMemo(() => {
    const vals: number[] = [];
    for (const row of chartData) {
      if (Number.isFinite(row.predicted)) vals.push(row.predicted);
      if (row.cgm != null && Number.isFinite(row.cgm)) vals.push(row.cgm);
      if (row.fingerstick != null && Number.isFinite(row.fingerstick)) vals.push(row.fingerstick);
    }
    return computeLogbookYAxis(vals);
  }, [chartData]);

  const xTicks = useMemo(() => computeLogbookXTicks(maxTime), [maxTime]);

  const bolusMarkers = useMemo(() => {
    if (!boluses || boluses.length === 0) return [];
    return boluses
      .filter((b) => b.offset_min >= -10 && b.offset_min <= maxTime)
      .map((b) => {
        const xPos = Math.max(0, Math.min(maxTime, Math.round(b.offset_min)));
        const isExt = b.type === 'extended' || b.duration_min > 0;
        const xEnd = isExt ? Math.min(maxTime, xPos + Math.max(5, b.duration_min)) : xPos;
        return {
          ...b,
          xPos,
          xEnd,
          isExt,
          shortLabel: formatShortBolusMarker(b),
        };
      });
  }, [boluses, maxTime]);

  if (chartData.length === 0) return null;

  return (
    <ResponsiveContainer width="100%" height="100%">
      <ComposedChart data={chartData} margin={{ top: 20, right: 14, left: 4, bottom: 2 }}>
        <CartesianGrid strokeDasharray="3 3" stroke="rgba(255,255,255,0.05)" vertical={false} />
        <XAxis
          dataKey="time"
          type="number"
          domain={[0, maxTime]}
          ticks={xTicks}
          stroke="var(--text-muted)"
          tick={{ fontSize: 10 }}
          tickFormatter={(v: number) => `${v}m`}
        />
        <YAxis
          domain={yAxis.domain}
          ticks={yAxis.ticks}
          width={38}
          allowDataOverflow={false}
          stroke="var(--text-muted)"
          tick={{ fontSize: 10 }}
          tickFormatter={(v: number) => `${Math.round(v)}`}
        />
        <Tooltip
          contentStyle={{
            background: 'var(--bg-darker)',
            border: '1px solid var(--border-color)',
            borderRadius: '8px',
            fontSize: '0.75rem',
          }}
          formatter={(value: unknown, name: unknown) => {
            const label =
              name === 'predicted' ? 'Predicted' : name === 'fingerstick' ? 'Fingerstick' : 'CGM';
            return [`${Math.round(Number(value))} mg/dL`, label];
          }}
          labelFormatter={(label) => `T+${label} min`}
        />
        <ReferenceLine y={70} stroke="rgba(239,68,68,0.4)" strokeDasharray="3 3" />
        <ReferenceLine y={180} stroke="rgba(250,204,21,0.3)" strokeDasharray="3 3" />

        {bolusMarkers
          .filter((b) => b.isExt && b.xEnd > b.xPos)
          .map((b) => (
            <ReferenceArea
              key={`lb-wave-${b.id}`}
              x1={b.xPos}
              x2={b.xEnd}
              fill="rgba(168,85,247,0.10)"
              stroke="rgba(168,85,247,0.32)"
              strokeDasharray="3 3"
            />
          ))}

        {bolusMarkers.map((b) => {
          const color = b.isExt ? '#c084fc' : '#2dd4bf';
          return (
            <ReferenceLine
              key={`lb-bolus-${b.id}`}
              x={b.xPos}
              stroke={color}
              strokeWidth={1.5}
              strokeDasharray={b.is_future ? '2 2' : '3 2'}
              label={{
                value: b.shortLabel,
                position: 'top',
                fill: color,
                fontSize: 9,
                fontWeight: 700,
              }}
            />
          );
        })}

        <Line
          type="monotone"
          dataKey="predicted"
          stroke="var(--accent-cyan)"
          strokeWidth={1.8}
          dot={false}
          isAnimationActive={false}
          name="predicted"
        />
        <Line
          type="monotone"
          dataKey="cgm"
          stroke="rgba(255,255,255,0.75)"
          strokeWidth={1.5}
          strokeDasharray="4 3"
          dot={{ r: 2, fill: 'rgba(255,255,255,0.85)', strokeWidth: 0 }}
          isAnimationActive={false}
          name="cgm"
          connectNulls={false}
        />
        <Line
          type="linear"
          dataKey="fingerstick"
          stroke="none"
          strokeWidth={0}
          dot={{ r: 4.5, fill: '#f59e0b', stroke: '#0f172a', strokeWidth: 1.5 }}
          activeDot={{ r: 6, fill: '#fbbf24', stroke: '#0f172a', strokeWidth: 1.5 }}
          isAnimationActive={false}
          name="fingerstick"
          connectNulls={false}
        />
      </ComposedChart>
    </ResponsiveContainer>
  );
};

export default LogbookChart;
