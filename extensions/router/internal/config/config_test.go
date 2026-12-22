package config

import "testing"

func TestOrigin(t *testing.T) {
	t.Setenv("TEST_URL", "https://example.org:8080/")
	if Origin("TEST_URL", "", true).String() != "https://example.org:8080" {
		t.Fatal("bad origin")
	}
	for _, s := range []string{"http://example.org", "https://example.org/prefix", "https://user@example.org", "https://example.org?k=v", "file:///path", ""} {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("invalid origin accepted")
				}
			}()
			t.Setenv("TEST_URL", s)
			Origin("TEST_URL", "", true)
		}()
	}
}
