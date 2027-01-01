// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/johnnybravo-xyz/suchi/core/settings"
)

func TestArchiveKeyDoesNotReplaceLostKey(t *testing.T) {
	ctx := t.Context()
	d := newDemoTestDB(t)
	path := filepath.Join(t.TempDir(), ".decrypt-key")
	key, err := archiveKey(ctx, d, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.SaveVisionOCR(ctx, d, settings.VisionOCRConfig{Mode: "custom", APIKey: "vision-only"}, key); err != nil {
		t.Fatal(err)
	}
	if sealed, err := HasSealedCredentials(ctx, d); err != nil || !sealed {
		t.Fatalf("lost key would strand Vision OCR: %v", err)
	}
	if err := settings.Delete(ctx, d, settings.KeyVisionOCR); err != nil {
		t.Fatal(err)
	}
	secret := "test model credential"
	if err := settings.SaveLLMConfig(ctx, d, settings.LLMConfig{}, key, &secret); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := archiveKey(ctx, d, path); err == nil || !strings.Contains(err.Error(), "restore the original") {
		t.Fatalf("missing key with a saved model credential: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("startup must not create a replacement key: %v", err)
	}
}
