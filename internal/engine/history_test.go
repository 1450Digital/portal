package engine

import "testing"

func TestMask(t *testing.T) {
	for in, want := range map[string]string{
		"":                                 `""`,
		"short":                            "•••••",
		"twelve-chars":                     "tw••••",
		"sk_live_51HxAbCdEfGhIjKl":         "sk_l••••IjKl",
		"postgres://app:hunter2@db:5432/x": "postgres://app:••••@db:5432/x",
		"https://api.example.com/v1":       "https://api.example.com/v1",
		"https://abc123@o4507.ingest.sentry.io/42": "https://••••@o4507.ingest.sentry.io/42",
		"https://api.x.com/v1?key=s3cret&a=b":      "https://api.x.com/v1?••••",
		"redis://:pw@10.0.4.12:6379":               "redis://:••••@10.0.4.12:6379",
	} {
		if got := Mask(in); got != want {
			t.Errorf("Mask(%q) = %q, want %q", in, got, want)
		}
	}
}
