package modules

import (
	"crypto/ed25519"
	_ "embed"
)

//go:embed release_keys.txt
var releaseKeys string

// TrustedKeys is the release signing keys this sax was built with. A bad
// entry is a build mistake: it panics, so tests catch it.
func TrustedKeys() []ed25519.PublicKey {
	keys, err := ParsePublicKeys(releaseKeys)
	if err != nil {
		panic("internal/modules/release_keys.txt: " + err.Error())
	}
	return keys
}
