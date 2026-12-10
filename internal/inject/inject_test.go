package inject

import (
	"strings"
	"testing"
)

func TestEnvironOverridesWin(t *testing.T) {
	got := Environ([]string{"PATH=/bin", "PORT=1", "WEIRD=a=b"}, map[string]string{"PORT": "8080", "NEW": "x y"})
	if strings.Join(got, ";") != "NEW=x y;PATH=/bin;PORT=8080;WEIRD=a=b" {
		t.Fatalf("got %v", got)
	}
}
