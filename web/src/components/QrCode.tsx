import { useMemo } from 'react';
import { generateQrMatrix } from '../utils/qr';

interface QrCodeProps {
  value: string;
  size?: number;
  label?: string;
}

export function QrCode({ value, size = 188, label = 'QR code' }: QrCodeProps) {
  const matrix = useMemo(() => generateQrMatrix(value), [value]);
  const quiet = 4;
  const dim = matrix.length + quiet * 2;

  return (
    <div
      className="qr-frame"
      style={{
        display: 'inline-flex',
        padding: '10px',
        background: 'var(--bg-surface)',
        border: '1.5px solid var(--border-ink)',
        borderRadius: 'var(--radius-md)',
        boxShadow: 'var(--shadow-sm)',
      }}
    >
      <svg
        width={size}
        height={size}
        viewBox={`0 0 ${dim} ${dim}`}
        role="img"
        aria-label={label}
        shapeRendering="crispEdges"
      >
        <rect x={0} y={0} width={dim} height={dim} fill="var(--bg-surface)" />
        {matrix.map((row, r) =>
          row.map((dark, c) =>
            dark ? (
              <rect
                key={`${r}-${c}`}
                x={c + quiet}
                y={r + quiet}
                width={1}
                height={1}
                fill="var(--ink-primary)"
              />
            ) : null,
          ),
        )}
      </svg>
    </div>
  );
}
