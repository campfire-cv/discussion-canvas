// Dev-only gallery of infographic layouts: open /fixtures.html on the Vite dev server.
/* eslint-disable react-refresh/only-export-components -- page entry, not a component module */
import { useEffect, useState } from 'react'
import { createRoot } from 'react-dom/client'
import '../index.css'
import type { InfographicData, InfographicIcon, Viz, VizStatus } from '../ws/protocol'
import { positionInfographic } from './infographicLayout'
import { Infographic } from './Infographic'

const sizes: Record<string, [number, number]> = { 'cars-hero': [400, 300], 'car-teal': [240, 120], 'car-blue': [240, 120], 'car-white': [240, 120], balcony: [120, 120], poodle: [120, 120], bulldog: [120, 120] }
const ready = (id: string, file: string): InfographicIcon => ({ id, asset_id: id, content_url: `/fixtures/${file}.svg`, status: 'ready', alt: file, width: sizes[file]?.[0], height: sizes[file]?.[1] })
const pending = (id: string): InfographicIcon => ({ id, asset_id: id, content_url: '', status: 'generating' })
const failed = (id: string): InfographicIcon => ({ id, asset_id: id, content_url: '', status: 'failed', error: 'F13 timed out' })

const fixtures: { title: string; data: InfographicData }[] = [
  {
    title: 'Saturday walk through Neukölln',
    data: {
      layout: 'map',
      route: true,
      description: 'Landmarks in walking order, from Hermannplatz to the canal.',
      items: [
        { id: 'hermannplatz', label: 'Hermannplatz', description: 'Start at the U-Bahn', lat: 52.4867, lon: 13.4247, icon_id: 'cup' },
        { id: 'feld', label: 'Tempelhofer Feld', description: 'Herrfurthstraße entrance', lat: 52.4826, lon: 13.4180 },
        { id: 'weser', label: 'Weserstraße', description: 'Cafés and bars', lat: 52.4884, lon: 13.4330, icon_id: 'beans' },
        { id: 'reuter', label: 'Reuterplatz', lat: 52.4918, lon: 13.4280 },
        { id: 'maybach', label: 'Maybachufer market', description: 'Tuesdays and Fridays by the Landwehrkanal', lat: 52.4935, lon: 13.4210 },
      ],
      icons: [ready('cup', 'bowl'), pending('beans')],
    },
  },
  {
    title: 'EV Comparison: Model 3 vs. ID.3 vs. BYD Dolphin',
    data: {
      layout: 'comparison',
      description: 'Entry-level European EVs, 2024 base models.',
      hero_icon_id: 'hero',
      items: [
        { id: 'byd', label: 'BYD Dolphin', description: 'Compact urban hatch', icon_id: 'c1', facts: [
          { label: 'Starting price', value: '~€30,990' }, { label: 'WLTP range', value: '427 km' }, { label: 'DC fast charge (10–80%)', value: '29 min (88 kW)' }, { label: '0–100 km/h', value: '7.0 s' } ] },
        { id: 'id3', label: 'VW ID.3', description: 'Balanced European daily hatchback', icon_id: 'c2', facts: [
          { label: 'Starting price', value: '~€36,900' }, { label: 'WLTP range', value: '428 km' }, { label: 'DC fast charge (10–80%)', value: '35 min (120 kW)' }, { label: '0–100 km/h', value: '7.4 s' } ] },
        { id: 'm3', label: 'Tesla Model 3', description: 'Aerodynamic electric sedan', icon_id: 'c3', facts: [
          { label: 'Starting price', value: '~€42,490' }, { label: 'WLTP range', value: '513 km' }, { label: 'DC fast charge (10–80%)', value: '25 min (170 kW)' }, { label: '0–100 km/h', value: '6.1 s' } ] },
      ],
      icons: [ready('hero', 'cars-hero'), ready('c1', 'car-teal'), ready('c2', 'car-blue'), ready('c3', 'car-white')],
    },
  },
  {
    title: 'Miniature Poodle vs. French Bulldog',
    data: {
      layout: 'comparison',
      description: 'For an apartment-dwelling family with kids in Berlin.',
      hero_icon_id: 'hero',
      items: [
        { id: 'poodle', label: 'Miniature Poodle', icon_id: 'p', facts: [
          { label: 'Size', value: '28–38 cm · 5–9 kg' }, { label: 'Coat', value: 'Curly, very low shedding' },
          { label: 'Grooming', value: 'Clip every 6–8 weeks' }, { label: 'Energy', value: 'High — needs puzzles' },
          { label: 'With kids', value: 'Gentle, playful' } ] },
        { id: 'frenchie', label: 'French Bulldog', icon_id: 'f', facts: [
          { label: 'Size', value: '28–33 cm · 8–13 kg' }, { label: 'Coat', value: 'Smooth, light shedding' },
          { label: 'Grooming', value: 'Weekly brush' }, { label: 'Energy', value: 'Low–moderate' },
          { label: 'With kids', value: 'Affectionate, sturdy' } ] },
      ],
      icons: [ready('hero', 'balcony'), ready('p', 'poodle'), ready('f', 'bulldog')],
    },
  },
  {
    title: 'Yearly cost of a dog in Berlin',
    data: {
      layout: 'range',
      description: 'Recurring costs per year. Bulldogs run higher on vet bills because of breathing and skin issues.',
      unit: '€ / year',
      hero_icon_id: 'hero',
      series: [{ id: 'p', label: 'Miniature Poodle' }, { id: 'f', label: 'French Bulldog' }],
      items: [
        { id: 'vet', label: 'Vet & insurance', icon_id: 'vet', values: [{ series: 'p', low: 400, high: 700 }, { series: 'f', low: 800, high: 1500 }] },
        { id: 'food', label: 'Food & daily care', icon_id: 'food', values: [{ series: 'p', low: 500, high: 700 }, { series: 'f', low: 500, high: 700 }] },
        { id: 'groom', label: 'Grooming', description: 'Poodle clips every 6–8 weeks', values: [{ series: 'p', low: 500, high: 800 }, { series: 'f', low: 50, high: 150 }] },
        { id: 'tax', label: 'Hundesteuer', description: 'Fixed municipal rate', values: [{ series: 'p', value: 120, low: 120, high: 120 }, { series: 'f', low: 120, high: 120 }] },
      ],
      icons: [pending('hero'), ready('vet', 'stethoscope'), ready('food', 'bowl')],
    },
  },
  {
    title: 'Puppy training in Berlin: price per session',
    data: {
      layout: 'range',
      unit: '€ / session',
      items: [
        { id: 'group', label: 'Welpengruppe', description: 'Puppy group, 8–16 weeks', low: 15, high: 25 },
        { id: 'junior', label: 'Junghundekurs', description: 'Adolescent, 4–9 months', low: 20, high: 30 },
        { id: 'private', label: 'Einzeltraining', description: 'Private, per hour', low: 60, high: 90, value: 75 },
      ],
      icons: [],
    },
  },
  {
    title: 'Puppy starter kit',
    data: {
      layout: 'bar',
      description: 'Typical one-off setup cost, about €245 in total.',
      unit: '€',
      hero_icon_id: 'hero',
      items: [
        { id: 'sleep', label: 'Sleep & crate', value: 90, low: 60, high: 120 },
        { id: 'walk', label: 'Walk & safety', value: 45, low: 30, high: 60 },
        { id: 'feed', label: 'Feeding', value: 40, low: 30, high: 50, icon_id: 'bowl' },
        { id: 'groom', label: 'Grooming & care', value: 35 },
        { id: 'play', label: 'Play & training', value: 35 },
      ],
      icons: [failed('hero'), pending('bowl')],
    },
  },
]

type Shown = { title: string; data: InfographicData; status?: VizStatus; svg?: undefined } | { title: string; svg: string; data?: undefined; status?: VizStatus }

/** `?sessions=id,id` shows the live infographics of those sessions (via the /api proxy). */
async function loadSessions(ids: string[]): Promise<Shown[]> {
  const shown: Shown[] = []
  for (const id of ids) {
    // The main server serves the snapshot at /canvas; the transcript-sim bench nests it in the session.
    const canvas = await fetch(`/api/sessions/${id}/canvas`)
    const snapshot = canvas.ok
      ? await canvas.json() as { visualizations?: Viz[] }
      : (await (await fetch(`/api/sessions/${id}`)).json() as { snapshot: { visualizations?: Viz[] } }).snapshot
    for (const viz of snapshot.visualizations ?? []) {
      const data = viz.data as InfographicData | undefined
      if (viz.removed) continue
      if (viz.kind === 'infographic' && data?.items?.length) shown.push({ title: viz.title, data, status: viz.status })
      const url = (viz.data as { content_url?: string } | undefined)?.content_url
      if (viz.kind === 'svg' && url) shown.push({ title: viz.title, svg: url, status: viz.status })
    }
  }
  return shown
}

function Gallery() {
  const sessions = new URLSearchParams(location.search).get('sessions')
  const [live, setLive] = useState<Shown[]>()
  useEffect(() => {
    if (sessions) void loadSessions(sessions.split(',').filter(Boolean)).then(setLive)
  }, [sessions])
  const shown: Shown[] = sessions ? live ?? [] : fixtures
  return (
    <div style={{ display: 'flex', flexWrap: 'wrap', gap: 32, padding: 32, alignItems: 'flex-start', height: '100vh', overflow: 'auto', boxSizing: 'border-box' }}>
      {shown.map(({ title, data, status, svg }) => {
        if (svg || !data) {
          return (
            <figure key={title} style={{ margin: 0, width: 640, background: '#f7f6f2', borderRadius: 20, padding: 16 }}>
              <figcaption style={{ font: '700 22px inherit', marginBottom: 12, color: '#14181d' }}>{title}</figcaption>
              <img src={svg ?? ''} alt={title} style={{ width: '100%', display: 'block' }} />
            </figure>
          )
        }
        const { width, height } = positionInfographic(data, title)
        return (
          <div key={title} style={{ width, height }}>
            <Infographic title={title} data={data} status={status ?? 'ready'} />
          </div>
        )
      })}
    </div>
  )
}

createRoot(document.getElementById('root')!).render(<Gallery />)
