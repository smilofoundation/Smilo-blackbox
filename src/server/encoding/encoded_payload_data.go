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
	"errors"

	"github.com/sirupsen/logrus"
	"golang.org/x/crypto/sha3"

	"io/ioutil"

	"Smilo-blackbox/src/crypt"
)

// EncodedPayloadData holds the encoded payload data (sender,nonce,cipher,recipientNonce and list)
type EncodedPayloadData struct {
	Sender         []byte
	Nonce          []byte
	Cipher         []byte
	RecipientNonce []byte
	RecipientList  [][]byte
}

// Serialize obj
func (e *EncodedPayloadData) Serialize() *[]byte {
	var buffer = bytes.NewBuffer([]byte{})
	serializeBytes(e.Sender, buffer)
	serializeBytes(e.Cipher, buffer)
	serializeBytes(e.Nonce, buffer)
	serializeArray(e.RecipientList, buffer)
	serializeBytes(e.RecipientNonce, buffer)
	ret, err := ioutil.ReadAll(buffer)
	if err != nil {
		logrus.WithError(err).Error("Could not read buffer, serialization failed!")
		ret = []byte{}
	}
	return &ret
}

// Deserialize obj
func Deserialize(encodedPayload []byte) *EncodedPayloadData {
	e := EncodedPayloadData{}
	buffer := bytes.NewBuffer(encodedPayload)
	e.Sender = deserializeBytes(buffer)
	e.Cipher = deserializeBytes(buffer)
	e.Nonce = deserializeBytes(buffer)
	e.RecipientList = deserializeArray(buffer)
	e.RecipientNonce = deserializeBytes(buffer)
	return &e
}

// EncodePayloadData encode payload data
func EncodePayloadData(payload []byte, sender []byte, recipients [][]byte) (*EncodedPayloadData, error) {
	masterkey, err := crypt.NewRandomKey()
	if err != nil {
		return nil, err
	}
	recipientsNonce, err := crypt.NewRandomNonce()
	if err != nil {
		return nil, err
	}
	nonce, err := crypt.NewRandomNonce()
	if err != nil {
		return nil, err
	}
	cipher := crypt.EncryptPayload(masterkey, payload, nonce)
	senderPrivate := crypt.GetPrivateKey(sender)
	recipientsEncryptedKey := make([][]byte, len(recipients))
	for i := 0; i < len(recipients); i++ {
		sharedKey := crypt.ComputeSharedKey(senderPrivate, recipients[i])
		recipientsEncryptedKey[i] = crypt.EncryptPayload(sharedKey, masterkey, recipientsNonce)
	}
	e := EncodedPayloadData{
		Sender:         sender,
		Cipher:         cipher,
		Nonce:          nonce,
		RecipientNonce: recipientsNonce,
		RecipientList:  recipientsEncryptedKey,
	}
	return &e, nil
}

// MasterKey opens the box of the key "to" and gives the key which encrypts the cipher text, nil when no box opens.
func (e *EncodedPayloadData) MasterKey(to []byte) []byte {
	var publicKey = to
	privateKey := crypt.GetPrivateKey(e.Sender)
	if privateKey == nil {
		privateKey = crypt.GetPrivateKey(to)
		publicKey = e.Sender
	}
	sharedKey := crypt.ComputeSharedKey(privateKey, publicKey)

	var masterKey []byte
	for _, recipient := range e.RecipientList {
		masterKey = crypt.DecryptPayload(sharedKey, recipient, e.RecipientNonce)
		if len(masterKey) > 0 {
			return masterKey
		}
	}
	return nil
}

// Decode will decode
func (e *EncodedPayloadData) Decode(to []byte) []byte {
	if masterKey := e.MasterKey(to); len(masterKey) > 0 {
		return crypt.DecryptPayload(masterKey, e.Cipher, e.Nonce)
	}
	return nil
}

// Sizes of the fields of a payload which this vault makes: a public key, a nonce of NaCl, and the box of a master key.
const (
	keySize   = 32
	nonceSize = 24
	boxSize   = keySize + 16 // a master key with the authenticator of the box

	// MaxBoxes is the most recipients (with the key of the sender) of a payload which a vault takes with a key: a push is
	// read and tried with every box of it.
	MaxBoxes = 1024
)

// rawKeyTag keeps a RawKey from ever being the hash of a whole payload (the key of a payload which is sent in one step).
const rawKeyTag = "smilo-blackbox raw payload key v1"

// RawKey is the key of a payload which does not depend on who it is sent to: the hash of the sender, the cipher text and its
// nonce. A raw transaction is stored (/storeraw) before its recipients are known, and the transaction which is signed holds
// this key, so the payload which the recipients get (/sendsignedtx) has the same cipher text, the same nonce and so the same
// key, whatever boxes it has.
func (e *EncodedPayloadData) RawKey() []byte {
	var buffer bytes.Buffer
	serializeBytes([]byte(rawKeyTag), &buffer)
	serializeBytes(e.Sender, &buffer)
	serializeBytes(e.Cipher, &buffer)
	serializeBytes(e.Nonce, &buffer)
	sum := sha3.Sum512(buffer.Bytes())
	return sum[:]
}

// WellFormed reports whether the fields have the sizes of a payload which this vault makes. A payload which comes from a
// peer is stored under its RawKey only when it does, so the key of an empty payload (which anyone could fill) is not one.
func (e *EncodedPayloadData) WellFormed() bool {
	return len(e.Sender) == keySize && len(e.Nonce) == nonceSize && len(e.RecipientNonce) == nonceSize &&
		len(e.Cipher) > 0 && len(e.RecipientList) > 0 && len(e.RecipientList) <= MaxBoxes && boxesHaveTheirSize(e.RecipientList)
}

func boxesHaveTheirSize(boxes [][]byte) bool {
	for _, box := range boxes {
		if len(box) != boxSize {
			return false
		}
	}
	return true
}

// ReEncodeRaw makes the payload of a raw transaction for its recipients: the same sender, cipher text and nonce (so the same
// RawKey), a box of the master key for each recipient and one for "own", the key of this vault which reads it back. "to" is
// the key which opens the stored payload.
func ReEncodeRaw(raw *EncodedPayloadData, to []byte, own []byte, recipients [][]byte) (*EncodedPayloadData, error) {
	masterKey := raw.MasterKey(to)
	if len(masterKey) == 0 {
		return nil, errors.New("the stored payload does not open with the key of this vault")
	}
	senderPrivate := crypt.GetPrivateKey(raw.Sender)
	if senderPrivate == nil {
		return nil, errors.New("the sender of the stored payload is not a key of this vault")
	}
	recipientsNonce, err := crypt.NewRandomNonce()
	if err != nil {
		return nil, err
	}
	keys := make([][]byte, 0, len(recipients)+1)
	keys = append(keys, own)
	for _, recipient := range recipients {
		if !bytes.Equal(recipient, own) {
			keys = append(keys, recipient)
		}
	}
	boxes := make([][]byte, len(keys))
	for i, key := range keys {
		boxes[i] = crypt.EncryptPayload(crypt.ComputeSharedKey(senderPrivate, key), masterKey, recipientsNonce)
	}
	return &EncodedPayloadData{
		Sender:         raw.Sender,
		Cipher:         raw.Cipher,
		Nonce:          raw.Nonce,
		RecipientNonce: recipientsNonce,
		RecipientList:  boxes,
	}, nil
}

func serializeBytes(data []byte, buffer *bytes.Buffer) {
	tmp := make([]byte, 8)
	size := len(data)
	buffer.Grow(size + 8)
	binary.BigEndian.PutUint64(tmp, uint64(size))
	_, err := buffer.Write(tmp)
	if err != nil {
		logrus.WithError(err).Error("Could not write to buffer, serialization failed!")
	}
	_, err = buffer.Write(data)
	if err != nil {
		logrus.WithError(err).Error("Could not write to buffer, serialization failed!")
	}
}

func serializeArray(data [][]byte, buffer *bytes.Buffer) {
	tmp := make([]byte, 8)
	buffer.Grow(8)
	binary.BigEndian.PutUint64(tmp, uint64(len(data)))
	_, err := buffer.Write(tmp)
	if err != nil {
		return
	}
	for _, i := range data {
		serializeBytes(i, buffer)
	}
}

func deserializeBytes(buffer *bytes.Buffer) []byte {
	var sizeB = make([]byte, 8)
	_, err := buffer.Read(sizeB)
	if err != nil {
		logrus.WithError(err).Error("Could not buffer.Read")
		return []byte{}
	}
	size := binary.BigEndian.Uint64(sizeB)
	// the length is the word of whoever sent the payload: a larger one than
	// there is left gives what is left, also when it does not fit an int
	if size > uint64(buffer.Len()) {
		size = uint64(buffer.Len())
	}
	data := buffer.Next(int(size))
	return data
}

func deserializeArray(buffer *bytes.Buffer) [][]byte {
	sizeB := buffer.Next(8)
	if len(sizeB) < 8 {
		logrus.Error("Could not read the size of an array")
		return nil
	}
	size := binary.BigEndian.Uint64(sizeB)
	// The count is the word of whoever sent the payload. Each element takes at
	// least the 8 bytes of its length, a larger count is not a payload: it must
	// not decide how much is allocated or how long the loop runs.
	if size > uint64(buffer.Len())/8 {
		logrus.WithField("count", size).Error("An array has more elements than the payload can hold")
		return nil
	}
	data := make([][]byte, size)
	for i := uint64(0); i < size; i++ {
		if buffer.Len() < 8 {
			logrus.Error("An array ends before its last element")
			return nil
		}
		data[i] = deserializeBytes(buffer)
	}
	return data
}
