package vector

import (
	"math"
	"math/bits"
)

const (
	float32Encoding = "float32"
	int8Encoding    = "int8"
	int4Encoding    = "int4"
	binaryEncoding  = "binary"
)

func compactSize(encoding string, n int) int {
	switch encoding {
	case int8Encoding:
		return n
	case int4Encoding:
		return (n + 1) / 2
	case binaryEncoding:
		return (n + 7) / 8
	default:
		return n * 4
	}
}

// Each compressed row is independently scaled, so no training or global
// codebook has to be rebuilt when vectors are added. Keep all math in float64
// since valid float32 vectors can exceed float32 norm or dot-product range.
func encodeCompact(v []float32, encoding string) (blob []byte, norm, scale, center float64) {
	blob = make([]byte, compactSize(encoding, len(v)))
	if encoding == binaryEncoding {
		for _, x := range v {
			center += float64(x)
		}
		center /= float64(len(v))
		up := 0
		for i, x := range v {
			d := float64(x) - center
			scale += math.Abs(d)
			if d >= 0 {
				blob[i>>3] |= 1 << uint(i&7)
				up++
			}
		}
		scale /= float64(len(v))
		hi, lo := center+scale, center-scale
		return blob, math.Sqrt(float64(up)*hi*hi + float64(len(v)-up)*lo*lo), scale, center
	}
	for _, x := range v {
		scale = max(scale, math.Abs(float64(x)))
	}
	if encoding == int8Encoding {
		scale /= 127
	} else {
		scale /= 7
	}
	if scale == 0 {
		return blob, 0, 0, 0
	}
	var sum float64
	for i, x := range v {
		code := int(math.Round(float64(x) / scale))
		if encoding == int8Encoding {
			blob[i] = byte(int8(code))
		} else {
			blob[i>>1] |= byte(code&15) << uint(4*(i&1))
		}
		sum += float64(code * code)
	}
	return blob, scale * math.Sqrt(sum), scale, 0
}

// binaryLookup gives the dot product of each possible sign byte against the
// full precision query. The last byte never contributes padded components.
func binaryLookup(q []float32) [][256]float64 {
	lut := make([][256]float64, (len(q)+7)/8)
	for i, v := range q {
		lut[i>>3][0] -= float64(v)
	}
	for j := range lut {
		for i := 1; i < 256; i++ {
			bit := 8*j + bits.TrailingZeros8(uint8(i))
			lut[j][i] = lut[j][i&(i-1)]
			if bit < len(q) {
				lut[j][i] += 2 * float64(q[bit])
			}
		}
	}
	return lut
}

func compactDot(q []float32, blob []byte, encoding string, lut [][256]float64) float64 {
	dot := 0.0
	switch encoding {
	case int8Encoding:
		for i, x := range blob {
			dot += float64(q[i]) * float64(int8(x))
		}
	case int4Encoding:
		for i, x := range q {
			v := int8(blob[i>>1]<<uint(4*(1-(i&1)))) >> 4
			dot += float64(x) * float64(v)
		}
	case binaryEncoding:
		for i, b := range blob {
			dot += lut[i][b]
		}
	}
	return dot
}
