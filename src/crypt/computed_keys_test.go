package crypt

import (
	"testing"

	"github.com/twystd/tweetnacl-go"
)

// The shared keys of a vault are kept, and the cache does not grow without a bound: the sender of a payload which a peer pushes
// is a key of the peer's choice.
func TestComputedKeysAreBounded(t *testing.T) {
	saved := maxComputedKeys
	maxComputedKeys = 50
	defer func() { maxComputedKeys = saved }()
	own, err := tweetnacl.CryptoBoxKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2*maxComputedKeys+10; i++ {
		other, err := tweetnacl.CryptoBoxKeyPair()
		if err != nil {
			t.Fatal(err)
		}
		if len(ComputeSharedKey(own.SecretKey, other.PublicKey)) != 32 {
			t.Fatal("no shared key")
		}
		mutex.RLock()
		size := len(computedKeys)
		mutex.RUnlock()
		if size > maxComputedKeys {
			t.Fatalf("%d keys are kept", size)
		}
	}
}
