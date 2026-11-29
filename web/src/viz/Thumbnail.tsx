import type { CanvasItem } from '../canvas/types'
import { Infographic } from './Infographic'

/**
 * A visualization drawn small. Not a separate rendering: an SVG viz is the
 * same `<img>` the canvas shows and an infographic is the same component, both
 * scaled down by their box, so a thumbnail can never disagree with the canvas.
 *
 * Used by the corner overview (`ui/VizOverview.tsx`), where the box is a grid
 * cell rather than the canvas.
 */
export function VizThumbnail({ item }: { item: CanvasItem }) {
  if (item.kind === 'infographic') {
    return (
      <Infographic
        title={item.title}
        data={item.data}
        status={item.status}
        statusDetail={item.statusDetail}
      />
    )
  }
  return <img src={item.url} alt='' loading='lazy' draggable={false} />
}
