package assets

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"image/png"
	"testing"
)

func TestEmbeddedAvatar(test *testing.T) {
	img, err := png.Decode(bytes.NewReader(avatar))
	if err != nil {
		test.Fatal(err)
	}

	if img.Bounds().Dx() != 100 || img.Bounds().Dy() != 100 {
		test.Fatal(img.Bounds())
	}

	if fmt.Sprintf("%x", sha256.Sum256(avatar)) != "2f2b7a2bcc1683e1c8c8e965d8e2210c87f5089adf1e9e8b978fdfd166543866" {
		test.Fatal("unexpected Icons8 asset")
	}
}
