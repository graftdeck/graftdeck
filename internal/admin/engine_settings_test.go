package admin

import (
	"testing"

	"github.com/graftdeck/graftdeck/internal/config"
)

// A switch of the Android engine needs its pool at 0 and nothing turned it back on; the switch now keeps one ready
// device when the memory estimate has room for it, and leaves the pool off when it has not or memory is unknown.
func TestAndroidEngineSwitchTurnsThePoolBackOnWhenItFits(t *testing.T) {
	file := []byte(`{"backend":{"kind":"x86sim","enabled":["x86sim","android"],"x86sim":{"pool":{"size":2}},"android":{"pool":{"size":0}}}}`)
	image := "system-images;android-35;google_apis_playstore;x86_64"
	for _, tc := range []struct {
		memory float64
		want   int
	}{
		{23000, 1}, // 6144 host + 2 iPhones x 3584 + 3584 = 16896 MiB fits
		{16000, 0}, // does not fit
		{0, 0},     // unknown
	} {
		req := addEngineRequest{Kind: config.AndroidEmulatorEngine, Switch: true, SystemImage: &image, hostMemoryMiB: tc.memory}
		out, err := req.apply(file)
		if err != nil {
			t.Fatal(err)
		}
		c, err := config.Parse(out)
		if err != nil || c.Backend.Android.Engine != config.AndroidEmulatorEngine || c.Backend.Android.Pool.Size != tc.want {
			t.Fatalf("memory %v MiB: engine %q pool %d, want pool %d (%v)", tc.memory, c.Backend.Android.Engine, c.Backend.Android.Pool.Size, tc.want, err)
		}
	}
}

// Physical phones are an Android engine of their own: the switch keeps their pool off (a phone is leased as it is,
// and the configuration refuses a pool for phones) and the engine is labelled an Android one.
func TestAndroidEngineSwitchToPhysicalPhones(t *testing.T) {
	file := []byte(`{"backend":{"kind":"x86sim","enabled":["x86sim","android"],"android":{"pool":{"size":0},
		"models":{"Pixel 8":""},"default_model":"Pixel 8","phones":[{"serial":"35221FDH2000AB","model":"Pixel 8","organization":"o_a1"}]}}}`)
	req := addEngineRequest{Kind: config.AndroidPhysicalEngine, Switch: true, hostMemoryMiB: 64000}
	out, err := req.apply(file)
	if err != nil {
		t.Fatal(err)
	}
	c, err := config.Parse(out)
	if err != nil || !c.Backend.Android.IsPhysical() || c.Backend.Android.Pool.Size != 0 {
		t.Fatalf("engine %q pool %d (%v)", c.Backend.Android.Engine, c.Backend.Android.Pool.Size, err)
	}
	if k := KindForBackend("android", c); k.ID != config.AndroidPhysicalEngine || k.Platform != "android" || k.Label != "Android · Physical phones" {
		t.Fatalf("kind: %+v", k)
	}
}
