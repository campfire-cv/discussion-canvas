package infographic

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/yoavschneider/discussion-canvas/server/internal/geocode"
)

// maxGuessDistanceM caps how far a geocoded address may sit from the planner's own
// coordinates before the match is treated as a different place with the same street name.
const maxGuessDistanceM = 10_000

// Locate pins every map item with an address to its geocoded position. Items keep the
// planner's coordinates when the address can't be resolved (or resolves implausibly far
// away), and items with neither are dropped. It returns one note per adjustment for logs.
func Locate(ctx context.Context, g geocode.Geocoder, spec *Spec) ([]string, error) {
	if spec.Layout != "map" {
		return nil, nil
	}
	var notes []string
	kept := spec.Items[:0]
	for _, item := range spec.Items {
		address := strings.TrimSpace(item.Address)
		guessed := item.Lat != nil && item.Lon != nil
		if address != "" && g != nil {
			p, err := g.Geocode(ctx, address)
			switch {
			case ctx.Err() != nil:
				return notes, ctx.Err()
			case err != nil:
				notes = append(notes, fmt.Sprintf("%s: %v", item.ID, err))
			case guessed && distanceM(*item.Lat, *item.Lon, p.Lat, p.Lon) > maxGuessDistanceM:
				notes = append(notes, fmt.Sprintf("%s: geocoded %q far from the planner's position; kept the planner's", item.ID, address))
			default:
				if guessed {
					notes = append(notes, fmt.Sprintf("%s: moved %.0f m to its address", item.ID, distanceM(*item.Lat, *item.Lon, p.Lat, p.Lon)))
				}
				lat, lon := p.Lat, p.Lon
				item.Lat, item.Lon = &lat, &lon
			}
		}
		if item.Lat == nil || item.Lon == nil {
			notes = append(notes, fmt.Sprintf("%s: dropped, no position", item.ID))
			continue
		}
		kept = append(kept, item)
	}
	spec.Items = kept
	if len(kept) == 0 {
		return notes, errors.New("infographic: no map item could be located")
	}
	return notes, nil
}

func distanceM(lat1, lon1, lat2, lon2 float64) float64 {
	const r = 6_371_000
	p1, p2 := lat1*math.Pi/180, lat2*math.Pi/180
	dp, dl := p2-p1, (lon2-lon1)*math.Pi/180
	a := math.Sin(dp/2)*math.Sin(dp/2) + math.Cos(p1)*math.Cos(p2)*math.Sin(dl/2)*math.Sin(dl/2)
	return 2 * r * math.Asin(math.Sqrt(a))
}
