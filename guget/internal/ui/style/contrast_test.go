package style

import (
	"math"
	"testing"
)

func TestContrast(t *testing.T) {
	if got := Contrast(Color("#000000"), Color("#ffffff")); math.Abs(got-21) > 0.01 {
		t.Errorf("black on white = %.2f, want 21", got)
	}
	if got := Contrast(Color("#777777"), Color("#ffffff")); math.Abs(got-4.48) > 0.01 {
		t.Errorf("#777 on white = %.2f, want 4.48", got)
	}
}

func TestReadable(t *testing.T) {
	for _, test := range []struct{ color, background string }{
		{"#4c566a", "#2e3440"}, // made lighter
		{"#ea9d34", "#faf4ed"}, // made darker
	} {
		c, background := Color(test.color), Color(test.background)
		readable := Readable(c, background, 4.5)
		if got := Contrast(readable, background); got < 4.5 || got > 4.7 {
			t.Errorf("%s on %s became %v at %.2f, want just past 4.5", test.color, test.background, readable, got)
		}
		if Readable(readable, background, 4.5) != readable {
			t.Errorf("%v is readable and changed", readable)
		}
	}
	if got := Readable(Color("#333333"), Color("#222222"), 30); got != Color("#ffffff") {
		t.Errorf("unreachable ratio = %v, want white", got)
	}
}
