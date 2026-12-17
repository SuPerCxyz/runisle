package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"

	"runisle/internal/platform"
)

type browserProviderSettings struct {
	Providers       []platform.BrowserProviderConfig `json:"providers"`
	CredentialFiles map[string]string                `json:"credential_files"`
}

func configureBrowserProviders(service *platform.Service) error {
	file := os.Getenv("RUNISLE_BROWSER_PROVIDERS_FILE")
	if file == "" {
		return nil
	}
	raw, err := readSecretFile("RUNISLE_BROWSER_PROVIDERS", file, 128<<10)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	var settings browserProviderSettings
	if err := decoder.Decode(&settings); err != nil || decoder.Decode(new(any)) != io.EOF {
		return errors.New("invalid browser provider configuration")
	}
	for _, provider := range settings.Providers {
		if ref := provider.Driver.CredentialRef; ref != "" && settings.CredentialFiles[ref] == "" {
			return errors.New("missing file for a browser provider credential reference")
		}
	}
	return service.ConfigureBrowserProviders(settings.Providers, func(ctx context.Context, ref string) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return readSecretFile("BROWSER_PROVIDER_CREDENTIAL", settings.CredentialFiles[ref], 4096)
	})
}
