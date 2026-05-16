//go:build darwin

package sync

import "testing"

func TestValidateServerURL_Accepts(t *testing.T) {
	cases := []string{
		"https://example.com",
		"https://cal.example.com:8443/path",
		"http://localhost:5232",
		"http://127.0.0.1",
		"http://[::1]",
	}
	for _, in := range cases {
		in := in
		t.Run(in, func(t *testing.T) {
			if err := ValidateServerURL(in); err != nil {
				t.Errorf("ValidateServerURL(%q) returned error: %v; want nil", in, err)
			}
		})
	}
}

func TestValidateServerURL_Rejects(t *testing.T) {
	cases := []string{
		"",
		"cal.example.com",
		"http://example.com",
		"https://",
		"ftp://example.com",
	}
	for _, in := range cases {
		in := in
		t.Run(in, func(t *testing.T) {
			if err := ValidateServerURL(in); err == nil {
				t.Errorf("ValidateServerURL(%q) returned nil; want error", in)
			}
		})
	}
}
