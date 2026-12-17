package webplatform

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"mime"
	"strconv"
	"strings"

	"github.com/disintegration/imaging"
	"github.com/gen2brain/webp"
	_ "golang.org/x/image/webp"
)

func acceptsWebP(accept string) bool {
	for _, entry := range strings.Split(accept, ",") {
		mt, params, err := mime.ParseMediaType(strings.TrimSpace(entry))
		if err != nil || mt != "image/webp" {
			continue
		}
		if q := params["q"]; q != "" {
			n, err := strconv.ParseFloat(q, 64)
			if err != nil || !(n > 0 && n <= 1) {
				continue
			}
		}
		return true
	}
	return false
}

func transform(src asset, p ImagePreset, format string) (asset, error) {
	cfg, kind, err := image.DecodeConfig(bytes.NewReader(src.Data))
	if err != nil || (kind != "jpeg" && kind != "png" && kind != "webp") || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 8192 || cfg.Height > 8192 || int64(cfg.Width)*int64(cfg.Height) > 12_000_000 {
		return asset{}, errors.New("expected a JPEG, PNG or WebP of at most 12 megapixels")
	}
	source, err := imaging.Decode(bytes.NewReader(src.Data), imaging.AutoOrientation(true))
	if err != nil {
		return asset{}, err
	}
	var im image.Image
	if p.Fit == "cover" {
		im = imaging.Fill(source, p.Width, p.Height, imaging.Center, imaging.Lanczos)
	} else {
		im = imaging.Fit(source, p.Width, p.Height, imaging.Lanczos)
	}
	var out bytes.Buffer
	switch format {
	case "webp":
		err = webp.Encode(&out, im, webp.Options{Quality: p.Quality, Method: 2})
	case "jpeg":
		opaque := image.NewRGBA(im.Bounds())
		draw.Draw(opaque, opaque.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
		draw.Draw(opaque, opaque.Bounds(), im, im.Bounds().Min, draw.Over)
		err = jpeg.Encode(&out, opaque, &jpeg.Options{Quality: p.Quality})
	case "png":
		err = png.Encode(&out, im)
	default:
		return asset{}, errors.New("unsupported output format")
	}
	if err != nil {
		return asset{}, err
	}
	if out.Len() > maxAsset {
		return asset{}, errors.New("encoded image too large")
	}
	hash := sha256.Sum256(out.Bytes())
	return asset{Data: out.Bytes(), Digest: hex.EncodeToString(hash[:]), ContentType: "image/" + format}, nil
}
