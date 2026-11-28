import { useId, useMemo } from 'react'
import type { InfographicData, InfographicIcon, VizStatus } from '../ws/protocol'
import {
  drawingSize, drawingTop, infographicWidth, positionInfographic, wrap,
  type Chart, type Header, type Matrix, type TextLines,
} from './infographicLayout'
import './infographic.css'

type Props = {
  title: string
  data?: InfographicData
  status?: VizStatus
  statusDetail?: string
}

function Lines({ text, className, anchor }: { text: TextLines; className: string; anchor?: 'middle' | 'end' }) {
  return (
    <text x={text.x} y={text.y} className={className} textAnchor={anchor}>
      {text.lines.map((line, i) => (
        <tspan key={i} x={text.x} dy={i === 0 ? 0 : text.lineHeight}>{line}</tspan>
      ))}
    </text>
  )
}

function TextBlock({ text, x, y, className, columns, rows = 1, centered = false }: {
  text: string; x: number; y: number; className: string; columns: number; rows?: number; centered?: boolean
}) {
  return (
    <text x={x} y={y} className={className} textAnchor={centered ? 'middle' : undefined}>
      {wrap(text, columns, 1, rows).map((line, index) => (
        <tspan key={index} x={x} dy={index === 0 ? 0 : '1.25em'}>{line}</tspan>
      ))}
    </text>
  )
}

function imageURL(value: string) {
  try {
    const url = new URL(value, window.location.href)
    if (url.protocol === 'http:' || url.protocol === 'https:') return url.href
  } catch {
    return undefined
  }
}

/**
 * An F13 drawing clipped to a rounded frame. While F13 is still painting the slot
 * shimmers; a failed or missing drawing falls back to a monogram of its subject.
 */
function Drawing({ icon, x, y, size, label, clip, radius = 0.22, round = false }: {
  icon?: InfographicIcon; x: number; y: number; size: number; label: string; clip: string; radius?: number; round?: boolean
}) {
  const url = icon?.status === 'ready' ? imageURL(icon.content_url) : undefined
  const r = round ? size / 2 : size * radius
  const id = `${clip}-${Math.round(x)}-${Math.round(y)}`
  if (url) {
    return (
      <g>
        <clipPath id={id}><rect x={x} y={y} width={size} height={size} rx={r} /></clipPath>
        <rect x={x} y={y} width={size} height={size} rx={r} className="infographic-frame" />
        <image x={x} y={y} width={size} height={size} href={url} clipPath={`url(#${id})`}
          preserveAspectRatio="xMidYMid slice" aria-label={icon?.alt} />
        <rect x={x} y={y} width={size} height={size} rx={r} className="infographic-frame-edge" />
      </g>
    )
  }
  const pending = icon?.status === 'generating'
  const initial = Array.from(label.trim())[0]?.toUpperCase() ?? ''
  return (
    <g>
      <title>{pending ? 'Illustration in progress' : (icon?.error || label)}</title>
      <rect x={x} y={y} width={size} height={size} rx={r} className={pending ? 'infographic-slot infographic-pending' : 'infographic-slot'} />
      {!pending && (
        <text x={x + size / 2} y={y + size / 2} className="infographic-monogram" textAnchor="middle" dominantBaseline="central"
          style={{ fontSize: Math.round(size * 0.42) }}>{initial}</text>
      )}
    </g>
  )
}

function HeaderView({ header, icons, title, clip }: { header: Header; icons: Map<string, InfographicIcon>; title: string; clip: string }) {
  return (
    <g>
      <Lines text={header.title} className="infographic-title" />
      {header.description && <Lines text={header.description} className="infographic-detail" />}
      {header.legend?.map(({ x, y, series, color }) => (
        <g key={series.id}>
          <rect x={x} y={y - 9} width={18} height={10} rx={3} className={`infographic-series-${color}`} />
          <text x={x + 26} y={y} className="infographic-legend">{series.label}</text>
        </g>
      ))}
      {header.hero && (
        <Drawing icon={icons.get(header.hero.iconId)} x={header.hero.x} y={header.hero.y} size={header.hero.size}
          label={title} clip={clip} radius={0.16} />
      )}
    </g>
  )
}

function ChartView({ chart, icons, unit, clip }: { chart: Chart; icons: Map<string, InfographicIcon>; unit?: string; clip: string }) {
  return (
    <g>
      {chart.rows.map((row, i) => i % 2 === 1 && (
        <rect key={row.item.id} x={12} y={row.y} width={chart.plotX1 + 66} height={row.height} rx={10} className="infographic-band" />
      ))}
      {chart.ticks.map((tick) => (
        <g key={tick.x}>
          <line x1={tick.x} x2={tick.x} y1={chart.gridY0} y2={chart.gridY1} className="infographic-grid" />
          <text x={tick.x} y={chart.axisY} textAnchor="middle" className="infographic-tick">{tick.label}</text>
        </g>
      ))}
      {unit && <text x={24} y={chart.axisY} className="infographic-tick infographic-unit">{unit}</text>}
      {chart.zero !== undefined && <line x1={chart.zero} x2={chart.zero} y1={chart.gridY0} y2={chart.gridY1} className="infographic-zero" />}
      {chart.rows.map((row) => {
        const icon = row.item.icon_id ? icons.get(row.item.icon_id) : undefined
        return (
          <g key={row.item.id}>
            {row.icon && <Drawing icon={icon} x={row.icon.x} y={row.icon.y} size={row.icon.size} label={row.item.label} clip={clip} round />}
            <Lines text={row.label} className="infographic-label" />
            {row.description && <Lines text={row.description} className="infographic-small" />}
            {row.marks.map((mark) => (
              <g key={mark.series?.id ?? 'value'} className="infographic-mark">
                <title>{[row.item.label, mark.series?.label, `${mark.label}${unit ? ` ${unit}` : ''}`].filter(Boolean).join(' · ')}</title>
                <rect x={mark.x0 - 4} y={mark.y - 6} width={mark.x1 - mark.x0 + 60} height={26} fill="transparent" />
                {mark.x1 - mark.x0 >= 1 && (
                  <rect x={mark.x0} y={mark.y} width={mark.x1 - mark.x0} height={14} rx={mark.interval ? 7 : 4}
                    className={`infographic-series-${mark.color}`} />
                )}
                {mark.whisker && (
                  <path d={`M${mark.whisker[0]},${mark.y + 2}v10M${mark.whisker[0]},${mark.y + 7}H${mark.whisker[1]}M${mark.whisker[1]},${mark.y + 2}v10`}
                    className="infographic-whisker" />
                )}
                {mark.point !== undefined && (mark.x1 - mark.x0 < 1
                  ? <circle cx={mark.point} cy={mark.y + 7} r={7} className={`infographic-series-${mark.color} infographic-dot`} />
                  : <circle cx={mark.point} cy={mark.y + 7} r={4.5} className="infographic-point" />)}
                <text x={mark.labelX} y={mark.y + 11.5} className="infographic-value">{mark.label}</text>
              </g>
            ))}
          </g>
        )
      })}
    </g>
  )
}

function MatrixView({ matrix, icons, clip }: { matrix: Matrix; icons: Map<string, InfographicIcon>; clip: string }) {
  const bottom = matrix.rows.length ? matrix.rows[matrix.rows.length - 1].y + matrix.rows[matrix.rows.length - 1].height : 0
  return (
    <g>
      {matrix.rows.map((row, i) => (
        <rect key={i} x={matrix.x} y={row.y} width={matrix.width} height={row.height} rx={10}
          className={i % 2 === 0 ? 'infographic-band' : 'infographic-band-alt'} />
      ))}
      {matrix.columns.slice(1).map((col) => (
        <line key={col.item.id} x1={col.x} x2={col.x} y1={matrix.headerY + 8} y2={bottom || matrix.headerY + matrix.headerHeight - 8}
          className="infographic-divider" />
      ))}
      {matrix.columns.map((col) => (
        <g key={col.item.id}>
          <Drawing icon={col.item.icon_id ? icons.get(col.item.icon_id) : undefined} x={col.portrait.x} y={col.portrait.y}
            size={col.portrait.size} label={col.item.label} clip={clip} round />
          <Lines text={col.label} className="infographic-label" anchor="middle" />
          {col.description && <Lines text={col.description} className="infographic-small" anchor="middle" />}
        </g>
      ))}
      {matrix.rows.map((row, i) => (
        <g key={i}>
          <Lines text={row.label} className="infographic-criterion" />
          {row.cells.map((cell, j) => <Lines key={j} text={cell} className="infographic-cell" anchor="middle" />)}
        </g>
      ))}
    </g>
  )
}

export function Infographic({ title, data, status, statusDetail }: Props) {
  const uid = useId()
  const arrow = `${uid}-arrow`
  const clip = `${uid}-clip`
  const layout = useMemo(() => data && positionInfographic(data, title), [data, title])
  const width = layout?.width ?? infographicWidth
  const footer = layout && status === 'failed' ? 32 : 0
  const height = (layout?.height ?? 108) + footer
  const icons = new Map(data?.icons.map((icon) => [icon.id, icon]))
  const isProcess = data?.layout === 'steps'
  const pendingText = status === 'failed'
    ? statusDetail || 'Infographic generation failed'
    : status === 'generating' ? 'Planning layout…' : 'Infographic data is unavailable'

  return (
    <svg className="infographic" viewBox={`0 0 ${width} ${height}`} role="img" aria-label={title}>
      <title>{title}</title>
      {isProcess && (
        <defs>
          <marker id={arrow} markerWidth={7} markerHeight={7} refX={6} refY={3.5} orient="auto">
            <path d="M0,0 L7,3.5 L0,7 Z" className="infographic-arrow" />
          </marker>
        </defs>
      )}
      <rect width={width} height={height} rx={20} className="infographic-bg" />
      {!layout && (
        <>
          <TextBlock text={title} x={24} y={48} columns={(width - 48) / 14.5} className="infographic-title" />
          <TextBlock text={pendingText} x={24} y={80} columns={76} rows={2} className="infographic-detail" />
        </>
      )}
      {layout && <HeaderView header={layout.header} icons={icons} title={title} clip={clip} />}
      {layout?.chart && <ChartView chart={layout.chart} icons={icons} unit={data?.unit} clip={clip} />}
      {layout?.matrix && <MatrixView matrix={layout.matrix} icons={icons} clip={clip} />}
      {layout?.links.map(({ x1, y1, x2, y2 }, index) => (
        <path key={index}
          d={isProcess ? `M${x1},${y1} L${x2},${y2}` : `M${x1},${y1} C${(x1 + x2) / 2},${y1} ${(x1 + x2) / 2},${y2} ${x2},${y2}`}
          markerEnd={isProcess ? `url(#${arrow})` : undefined} className="infographic-link" />
      ))}
      {layout?.items.map(({ item, x, y, width, height, illustrated, marker, funnelWidth }) => {
        const icon = item.icon_id ? icons.get(item.icon_id) : undefined
        if (illustrated) {
          const center = width / 2
          return (
            <g key={item.id} transform={`translate(${x},${y})`} className="infographic-illustrated">
              <title>{[item.label, item.description].filter(Boolean).join('\n')}</title>
              {item.icon_id ? (
                <Drawing icon={icon} x={center - drawingSize / 2} y={drawingTop} size={drawingSize} label={item.label} clip={`${clip}-${item.id}`} />
              ) : (
                <circle cx={center} cy={drawingTop + drawingSize / 2} r={marker ? 30 : 12} className="infographic-slot" />
              )}
              {marker && (
                <g transform={item.icon_id ? `translate(${center - drawingSize / 2},${drawingTop + 10})` : `translate(${center},${drawingTop + drawingSize / 2})`}>
                  <circle r={item.icon_id ? 12 : 20} className="infographic-accent" />
                  <text textAnchor="middle" dominantBaseline="central" className="infographic-marker">{marker}</text>
                </g>
              )}
              <TextBlock text={item.label} x={center} y={132} columns={width / 8} rows={2} centered className="infographic-label" />
              {item.description && (
                <TextBlock text={item.description} x={center} y={168} columns={width / 6.8} centered className="infographic-small" />
              )}
            </g>
          )
        }
        const date = data?.layout === 'timeline' ? item.date : undefined
        const textX = icon ? 76 : 16
        const textWidth = width - textX - 16
        return (
          <g key={item.id} transform={`translate(${x},${y})`}>
            <title>{[item.label, item.date, item.description, item.value != null && `${item.value} ${data?.unit ?? ''}`].filter(Boolean).join('\n')}</title>
            {marker !== undefined && (
              <g>
                <circle cx={-32} cy={34} r={marker ? 12 : 6} className="infographic-accent" />
                <text x={-32} y={38} textAnchor="middle" className="infographic-marker">{marker}</text>
              </g>
            )}
            <rect width={width} height={height} rx={12} className="infographic-card" />
            {item.icon_id && <Drawing icon={icon} x={16} y={16} size={48} label={item.label} clip={`${clip}-${item.id}`} round />}
            <TextBlock text={item.label} x={textX} y={34} columns={textWidth / 9} className="infographic-label" />
            {date && <TextBlock text={date} x={textX} y={54} columns={textWidth / 7} className="infographic-date" />}
            {item.description && (
              <TextBlock text={item.description} x={textX} y={date ? 74 : 57} columns={textWidth / 7} rows={date || funnelWidth !== undefined ? 2 : 3} className="infographic-detail" />
            )}
            {funnelWidth !== undefined && (
              <g transform="translate(16, 100)">
                <rect width={width - 32} height={9} rx={4.5} className="infographic-track" />
                <rect x={(width - 32 - funnelWidth) / 2} width={funnelWidth} height={9} rx={4.5} className="infographic-series-0" />
                <text x={width - 32} y={-7} textAnchor="end" className="infographic-date">{item.value} {data?.unit}</text>
              </g>
            )}
          </g>
        )
      })}
      {footer > 0 && <TextBlock text={statusDetail || 'Infographic generation failed'} x={24} y={height - 18} columns={76} className="infographic-detail" />}
    </svg>
  )
}
