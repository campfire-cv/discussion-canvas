// Standalone bundle of the infographic renderer for the transcript-sim test bench,
// which is a plain HTML page served by Go. Build: npm run build:bench.
import { createRoot, type Root } from 'react-dom/client'
import type { InfographicData, VizStatus } from '../ws/protocol'
import { Infographic } from './Infographic'

const roots = new WeakMap<Element, Root>()

export function renderInfographic(container: Element, props: { title: string; data?: InfographicData; status?: VizStatus; statusDetail?: string }) {
  let root = roots.get(container)
  if (!root) {
    root = createRoot(container)
    roots.set(container, root)
  }
  root.render(<Infographic {...props} />)
}
