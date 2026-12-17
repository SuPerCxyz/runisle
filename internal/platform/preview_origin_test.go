package platform

import "testing"

func TestPreviewOrigins(t *testing.T) {
	service := new(Service)
	for _, entry := range [][2]string{
		{"https://console.example.test", "https://console.example.test:8081"},
		{"https://console.example.test", "https://preview.console.example.test"},
		{"https://example.test", "https://example.test/"},
		{"https://console.example.test", "https://user@preview.example.test"},
		{"https://console.example.test", "https://preview.example.test/path"},
		{"http://console.example.test", "http://preview.example.test"},
		{"http://127.0.0.1:8000", "http://127.0.0.1:8080"},
		{"http://127.0.0.1:8000", "https://preview.example.test"},
	} {
		if service.ConfigurePreview(entry[0], entry[1]) == nil {
			t.Fatal("unsafe origins accepted")
		}
	}
	for _, entry := range [][2]string{
		{"https://console.example.test", "https://preview.example.test"},
		{"http://127.0.0.1:8000", "http://127.0.0.2:8001"},
	} {
		if err := service.ConfigurePreview(entry[0], entry[1]); err == nil {
			t.Fatal("V3 preview origin re-enabled an ingress path")
		}
	}
}
