package art

import (
	"encoding/json"
	"os"
	"regexp"
	"testing"
)

func TestImageKeyVectors(t *testing.T) {
	data, err := os.ReadFile("testdata/imagekey.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name    string `json:"name"`
		Address string `json:"address"`
		Key     string `json:"key"`
		Cover   string `json:"coverKey"`
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("no vectors")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			if got := ImageKey(c.Address); got != c.Key {
				t.Errorf("ImageKey(%q) = %q, want %q", c.Address, got, c.Key)
			}
			if got := CoverKey(c.Address); got != c.Cover {
				t.Errorf("CoverKey(%q) = %q, want %q", c.Address, got, c.Cover)
			}
		})
	}
}

func TestCoverKeyShape(t *testing.T) {
	shape := regexp.MustCompile(`^[0-9a-f]{12}$`)
	large := "https://i.scdn.co/image/ab67616d0000b2730123456789abcdef01234567"
	medium := "spotify:image:ab67616d00001e020123456789abcdef01234567"
	small := "https://i.scdn.co/image/ab67616d000048510123456789abcdef01234567"
	for _, a := range []string{large, medium, small, "", "https://mosaic.scdn.co/640/x"} {
		if got := CoverKey(a); !shape.MatchString(got) {
			t.Errorf("CoverKey(%q) = %q", a, got)
		}
	}
	if CoverKey(large) != CoverKey(medium) {
		t.Error("two sizes of one image gave two keys")
	}
	if CoverKey(large) == CoverKey(small) {
		t.Error("the small copy shares the key of the large one")
	}
}
