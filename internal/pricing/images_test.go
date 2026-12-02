// Per-image cost math (#118): images × price_image with NO /1M divisor,
// the same saturation discipline as the token lines, and the multiplier
// scaling the image line too.
package pricing

import (
	"math"
	"testing"

	"llm-relay/internal/store"
)

func TestComputeImages(t *testing.T) {
	m := &store.Model{PriceIn: 100, PriceOut: 400, PriceCacheRead: 10, PriceCacheWrite: 0, PriceImage: 5000}

	// 3 images × 5000 = 15000 (plain multiply — a /1M divisor would make
	// this 0, which is the whole reason price_image is per-image).
	c := Compute(m, Tokens{Images: 3})
	if c.Images != 15000 {
		t.Errorf("images cost = %d, want 15000", c.Images)
	}
	if c.Total != 15000 {
		t.Errorf("total = %d, want 15000", c.Total)
	}

	// Image line and token lines add up into the total.
	c = Compute(m, Tokens{Prompt: 1_000_000, Completion: 500_000, Images: 2})
	// in = 1M×100/1M = 100; out = 0.5M×400/1M = 200; images = 10000.
	if c.In != 100 || c.Out != 200 || c.Images != 10000 {
		t.Errorf("lines = in %d out %d images %d, want 100/200/10000", c.In, c.Out, c.Images)
	}
	if c.Total != 100+200+10000 {
		t.Errorf("total = %d, want %d", c.Total, 100+200+10000)
	}

	// Zero price or zero images bills nothing; a negative image count
	// (corruption) clamps to 0 like the token counts.
	if c := Compute(m, Tokens{Images: 0}); c.Images != 0 {
		t.Errorf("0 images cost %d", c.Images)
	}
	if c := Compute(m, Tokens{Images: -7}); c.Images != 0 || c.Total != 0 {
		t.Errorf("negative images: cost %d total %d, want 0/0", c.Images, c.Total)
	}
	if c := Compute(&store.Model{PriceImage: 0}, Tokens{Images: 9}); c.Images != 0 {
		t.Errorf("free image cost %d", c.Images)
	}
}

func TestComputeImagesOverflow(t *testing.T) {
	// A hostile image count near int64 max times any price must saturate
	// at maxComponent, never wrap negative — and the total must stay
	// non-negative with the token lines folded in.
	m := &store.Model{PriceIn: 100, PriceImage: 8}
	c := Compute(m, Tokens{Prompt: 1000, Images: math.MaxInt64})
	if c.Images != maxComponent {
		t.Errorf("saturating images cost = %d, want maxComponent %d", c.Images, maxComponent)
	}
	if c.Total < 0 {
		t.Errorf("total wrapped negative: %d", c.Total)
	}
	// Every line saturated at once still sums without overflow (the
	// maxComponent = MaxInt64/8 bound).
	full := Costs{In: maxComponent, Out: maxComponent, Cache: maxComponent, Write: maxComponent, Images: maxComponent}
	if full.In+full.Out+full.Cache+full.Write+full.Images < 0 {
		t.Error("five saturated components overflow int64")
	}
}

func TestApplyMultiplierImages(t *testing.T) {
	c := Costs{Images: 100, Total: 100}
	ApplyMultiplier(&c, 2)
	if c.Images != 200 || c.Total != 200 {
		t.Errorf("×2: images %d total %d, want 200/200", c.Images, c.Total)
	}
	// A saturated image line times a big multiplier clamps at
	// maxComponent, not a wrapped negative.
	d := Costs{Images: maxComponent, Total: maxComponent}
	ApplyMultiplier(&d, 1000)
	if d.Images != maxComponent || d.Total != maxComponent {
		t.Errorf("saturated ×1000: images %d total %d, want maxComponent", d.Images, d.Total)
	}
}
