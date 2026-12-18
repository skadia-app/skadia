package settings

import "testing"

func TestAppURLRequiresAbsoluteHost(t *testing.T) {
	validate := KeysByKey["app.url"].Validate
	for _, value := range []string{"https://", "http://", "https:///path", "https://:443", "//app.example.test", "https://bad host", "https://[broken"} {
		if err := validate(value); err == nil {
			t.Errorf("accepted %q", value)
		}
	}
	for _, value := range []string{"http://localhost:8080", "http://192.0.2.1:8080", "https://app.example.test/path", "http://[::1]:8080", "https://app.example.test"} {
		if err := validate(value); err != nil {
			t.Errorf("rejected %q: %v", value, err)
		}
	}
}
