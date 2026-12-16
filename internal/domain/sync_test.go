package domain

import "testing"

func TestNormalizePocketBaseURL(t *testing.T) {
	for raw, want := range map[string]string{"": DefaultPocketBaseURL, "pb.example/": "https://pb.example", " pb.example/_/ ": "https://pb.example", "https://pb.example/_": "https://pb.example", "http://localhost:8090/path/": "http://localhost:8090/path"} {
		if got := NormalizePocketBaseURL(raw); got != want {
			t.Errorf("%q: got %q, want %q", raw, got, want)
		}
	}
}
