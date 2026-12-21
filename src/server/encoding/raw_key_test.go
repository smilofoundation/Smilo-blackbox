// Copyright 2019 The Smilo-blackbox Authors
// This file is part of the Smilo-blackbox library.
//
// The Smilo-blackbox library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The Smilo-blackbox library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the Smilo-blackbox library. If not, see <http://www.gnu.org/licenses/>.

package encoding

import (
	"bytes"
	"testing"

	"github.com/twystd/tweetnacl-go"
	"golang.org/x/crypto/sha3"

	"Smilo-blackbox/src/crypt"
)

// a key pair which this "vault" holds
func ownKey(t *testing.T) []byte {
	t.Helper()
	pair, err := tweetnacl.CryptoBoxKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	crypt.PutKeyPair(crypt.KeyPair{PrivateKey: pair.SecretKey, PublicKey: pair.PublicKey})
	return pair.PublicKey
}

// a public key of another vault: its private key is nowhere here
func otherKey(t *testing.T) []byte {
	t.Helper()
	pair, err := tweetnacl.CryptoBoxKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	return pair.PublicKey
}

func TestRawKeyDoesNotDependOnTheRecipients(t *testing.T) {
	own := ownKey(t)
	raw, err := EncodePayloadData([]byte("a private payload"), own, [][]byte{own})
	if err != nil {
		t.Fatal(err)
	}
	if !raw.WellFormed() {
		t.Fatal("a payload which this vault makes is not well formed")
	}
	a, b := ownKey(t), otherKey(t)

	one, err := ReEncodeRaw(raw, own, own, [][]byte{a})
	if err != nil {
		t.Fatal(err)
	}
	two, err := ReEncodeRaw(raw, own, own, [][]byte{a, b})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(one.RawKey(), raw.RawKey()) || !bytes.Equal(two.RawKey(), raw.RawKey()) {
		t.Fatal("the key of the payload changed with its recipients")
	}
	if len(raw.RawKey()) != 64 {
		t.Fatal("a RawKey is 64 bytes")
	}
	if len(one.RecipientList) != 2 || len(two.RecipientList) != 3 {
		t.Fatalf("boxes: %d and %d, want the own one and the recipients", len(one.RecipientList), len(two.RecipientList))
	}
	// the boxes differ, so the hash of all of it is another one for each
	if bytes.Equal(*one.Serialize(), *two.Serialize()) {
		t.Fatal("two recipient lists gave one payload")
	}
	// who reads it: the vault itself, the recipient whose key this vault holds; nobody else
	for name, e := range map[string]*EncodedPayloadData{"one": one, "two": two} {
		if got := e.Decode(own); !bytes.Equal(got, []byte("a private payload")) {
			t.Fatalf("%s: the own key reads %q", name, got)
		}
		if got := e.Decode(a); !bytes.Equal(got, []byte("a private payload")) {
			t.Fatalf("%s: a recipient reads %q", name, got)
		}
	}
	if got := one.Decode(ownKey(t)); len(got) != 0 {
		t.Fatalf("a key which is no recipient reads %q", got)
	}
}

func TestRawKeyIsNotTheHashOfAWholePayloadAndFollowsTheCipher(t *testing.T) {
	own := ownKey(t)
	raw, _ := EncodePayloadData([]byte("one"), own, [][]byte{own})
	whole := sha3.Sum512(*raw.Serialize())
	if bytes.Equal(raw.RawKey(), whole[:]) {
		t.Fatal("the RawKey is the hash of the whole payload")
	}
	other, _ := EncodePayloadData([]byte("one"), own, [][]byte{own})
	if bytes.Equal(raw.RawKey(), other.RawKey()) {
		t.Fatal("two payloads (new master key and nonce) have one RawKey")
	}
	moved := *raw
	moved.Sender = otherKey(t)
	if bytes.Equal(raw.RawKey(), moved.RawKey()) {
		t.Fatal("the sender is not in the RawKey")
	}
}

func TestWellFormed(t *testing.T) {
	own := ownKey(t)
	good, _ := EncodePayloadData([]byte("x"), own, [][]byte{own})
	if !good.WellFormed() {
		t.Fatal("a payload of this vault is not well formed")
	}
	full := *good
	full.RecipientList = make([][]byte, MaxBoxes)
	for i := range full.RecipientList {
		full.RecipientList[i] = make([]byte, boxSize)
	}
	if !full.WellFormed() {
		t.Fatal("a payload with the most boxes is not well formed")
	}
	for name, mutate := range map[string]func(e *EncodedPayloadData){
		"short sender":  func(e *EncodedPayloadData) { e.Sender = e.Sender[:31] },
		"short nonce":   func(e *EncodedPayloadData) { e.Nonce = e.Nonce[:23] },
		"short rnonce":  func(e *EncodedPayloadData) { e.RecipientNonce = nil },
		"no cipher":     func(e *EncodedPayloadData) { e.Cipher = nil },
		"no recipients": func(e *EncodedPayloadData) { e.RecipientList = nil },
		"a short box":   func(e *EncodedPayloadData) { e.RecipientList = [][]byte{e.RecipientList[0][:47]} },
		"a long box": func(e *EncodedPayloadData) {
			e.RecipientList = [][]byte{append(append([]byte{}, e.RecipientList[0]...), 0)}
		},
		"too many boxes": func(e *EncodedPayloadData) {
			e.RecipientList = make([][]byte, MaxBoxes+1)
			for i := range e.RecipientList {
				e.RecipientList[i] = make([]byte, boxSize)
			}
		},
		"everything nil": func(e *EncodedPayloadData) { *e = EncodedPayloadData{} },
	} {
		e := *good
		mutate(&e)
		if e.WellFormed() {
			t.Fatalf("%s: well formed", name)
		}
	}
}

func TestReEncodeRawRefusesWhatItCanNotOpen(t *testing.T) {
	own := ownKey(t)
	foreign := otherKey(t)
	raw, _ := EncodePayloadData([]byte("x"), own, [][]byte{own})
	if _, err := ReEncodeRaw(raw, foreign, own, [][]byte{foreign}); err == nil {
		t.Fatal("a payload was made with a key which does not open the stored one")
	}
	notOurs := *raw
	notOurs.Sender = foreign
	if _, err := ReEncodeRaw(&notOurs, own, own, [][]byte{foreign}); err == nil {
		t.Fatal("a payload was made for a sender whose key this vault does not hold")
	}
}

// The key of a stored raw payload is opened with the first key of the vault whatever key sent it (the client's "from"): a
// sender which is not the first key still gives the recipients, and the first key, a payload with its RawKey.
func TestReEncodeRawOfASenderWhichIsNotTheFirstKey(t *testing.T) {
	first := ownKey(t)
	sender := ownKey(t)
	raw, err := EncodePayloadData([]byte("sent by the second key"), sender, [][]byte{first})
	if err != nil {
		t.Fatal(err)
	}
	recipient := ownKey(t)
	again, err := ReEncodeRaw(raw, first, first, [][]byte{recipient})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again.RawKey(), raw.RawKey()) || !bytes.Equal(again.Sender, sender) {
		t.Fatal("the key or the sender changed")
	}
	for name, key := range map[string][]byte{"the first key of the vault": first, "a recipient": recipient} {
		if got := again.Decode(key); !bytes.Equal(got, []byte("sent by the second key")) {
			t.Fatalf("%s reads %q", name, got)
		}
	}
}
