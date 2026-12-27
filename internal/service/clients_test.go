package service

import "testing"

func TestValidateCallbackURL(t *testing.T) {
	tests := map[string]bool{
		"https://duonear.example/api/payrecon": true,
		"http://localhost:3000/hook":           true,
		"http://127.0.0.1:3000/hook":           true,
		"http://duonear.example/hook":          false,
		"ftp://localhost/hook":                 false,
		"/hook":                                false,
		"":                                     false,
	}
	for raw, valid := range tests {
		if err := validateCallbackURL(raw); (err == nil) != valid {
			t.Errorf("validateCallbackURL(%q) = %v, want valid = %v", raw, err, valid)
		}
	}
}
