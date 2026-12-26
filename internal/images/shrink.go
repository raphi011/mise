package images

import (
	"bytes"
	"context"
	"fmt"
	"image/jpeg"
	"io"
)

// JPEG is an encoded image.
type JPEG struct {
	Data          []byte
	Width, Height int
}

// Shrink validates an upload like Save and returns it as JPEG without
// metadata, once for each of the edges, largest first: the long edge is at
// most that many pixels. It stores nothing.
func (s *Store) Shrink(ctx context.Context, r io.Reader, edges ...int) ([]JPEG, error) {
	data, err := readUpload(r)
	if err != nil {
		return nil, err
	}
	if err := check(data); err != nil {
		return nil, err
	}
	release, err := s.slot(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	img, err := upright(data, edges[0])
	if err != nil {
		return nil, err
	}
	out := make([]JPEG, len(edges))
	for i, edge := range edges {
		img = resize(img, edge)
		var b bytes.Buffer
		if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: quality}); err != nil {
			return nil, fmt.Errorf("images: encode: %w", err)
		}
		out[i] = JPEG{Data: b.Bytes(), Width: img.Bounds().Dx(), Height: img.Bounds().Dy()}
	}
	return out, nil
}
