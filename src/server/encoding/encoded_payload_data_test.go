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
	"encoding/binary"
	"reflect"
	"testing"
)

func TestEncodedPayloadData_Serialize_Deserialize(t *testing.T) {
	a := EncodedPayloadData{
		Sender: []byte("abcde"),
		Cipher: []byte("asdfgh"),
		Nonce:  []byte("123456"),
		RecipientList: [][]byte{[]byte("123"),
			[]byte("456"),
			[]byte("789"),
		},
		RecipientNonce: []byte("qwerty"),
	}
	encodedString := a.Serialize()
	b := Deserialize(*encodedString)
	if !reflect.DeepEqual(a, *b) {
		t.Fail()
	}
}

// A payload says how many recipients it has and how long each field is, and it may come from anyone (/push). Neither
// number decides how much is allocated or how long the decoding takes.
func TestDeserializeHugeCountsAndLengths(t *testing.T) {
	number := func(n uint64) []byte {
		b := make([]byte, 8)
		binary.BigEndian.PutUint64(b, n)
		return b
	}
	field := func(size int) []byte { return append(number(uint64(size)), bytes.Repeat([]byte{1}, size)...) }
	head := bytes.Join([][]byte{field(32), field(48), field(24)}, nil)

	// the smaller first: without the bound the larger ones never end
	for _, count := range []uint64{500000, 1 << 40, 1 << 62, ^uint64(0)} {
		e := Deserialize(bytes.Join([][]byte{head, number(count), field(48), field(24)}, nil))
		if len(e.RecipientList) != 0 {
			t.Fatalf("a count of %d gave %d recipients", count, len(e.RecipientList))
		}
	}

	// a count which fits, of elements which are not there
	e := Deserialize(bytes.Join([][]byte{head, number(2), field(16)}, nil))
	if len(e.RecipientList) != 0 {
		t.Fatalf("a cut array gave %d recipients", len(e.RecipientList))
	}

	for _, length := range []uint64{1 << 62, ^uint64(0)} {
		e := Deserialize(bytes.Join([][]byte{number(length), {7, 7}}, nil))
		if !bytes.Equal(e.Sender, []byte{7, 7}) {
			t.Fatalf("a length of %d gave %x", length, e.Sender)
		}
	}

	// cut anywhere, a payload is decoded without a panic
	whole := (&EncodedPayloadData{Sender: []byte("a"), Cipher: []byte("b"), Nonce: []byte("c"),
		RecipientList: [][]byte{[]byte("d")}, RecipientNonce: []byte("e")}).Serialize()
	for i := 0; i <= len(*whole); i++ {
		Deserialize((*whole)[:i])
	}
}
