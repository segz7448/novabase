package vector

import (
	"math"
	"math/bits"
	"math/rand/v2"
	"sort"
	"sync"
)

const angularIndex = "angular12"
const angularPlanes = 12
const angularProbeCount = 384

// Angular signatures are locality-sensitive labels for cosine search, not
// embeddings or exact search results. One fixed set of random sign planes
// keeps insertion and lookup deterministic across restarts. This layout is
// versioned by the configuration value; never change the planes in place.
var angularSigns = sync.OnceValue(func() *[angularPlanes][8192]int8 {
	rng := rand.New(rand.NewPCG(29871, 92430))
	out := new([angularPlanes][8192]int8)
	for i := range out {
		for j := range out[i] {
			out[i][j] = 1
			if rng.Uint64()&1 == 0 {
				out[i][j] = -1
			}
		}
	}
	return out
})

func angularSignature(v []float32) (int, [angularPlanes]float64) {
	var cost [angularPlanes]float64
	var code int
	planes := angularSigns()
	for i := range planes {
		var margin float64
		plane := planes[i][:len(v)]
		for j, x := range v {
			margin += float64(x) * float64(plane[j])
		}
		if margin >= 0 {
			code |= 1 << i
		}
		cost[i] = math.Abs(margin)
	}
	return code, cost
}

type angularProbe struct {
	mask int
	cost float64
}

func angularProbes(v []float32) []int {
	code, margin := angularSignature(v)
	// A query close to several planes may cross any combination of them.
	// Score every possible cell by the combined margin and probe a fixed
	// number of cells. Enumerating masks avoids an order-dependent tie.
	probes := make([]angularProbe, 1<<angularPlanes)
	for mask := 1; mask < len(probes); mask++ {
		bit := bits.TrailingZeros(uint(mask))
		probes[mask] = angularProbe{mask, probes[mask&(mask-1)].cost + margin[bit]}
	}
	sort.Slice(probes, func(i, j int) bool {
		if probes[i].cost != probes[j].cost {
			return probes[i].cost < probes[j].cost
		}
		return probes[i].mask < probes[j].mask
	})
	out := make([]int, 0, angularProbeCount)
	for _, p := range probes[:min(angularProbeCount, len(probes))] {
		out = append(out, code^p.mask)
	}
	return out
}
