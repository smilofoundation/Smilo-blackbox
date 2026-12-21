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

package api

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"io/ioutil"
	"net/http"
	"sync"
	"time"

	"Smilo-blackbox/src/crypt"
	"Smilo-blackbox/src/data/types"
	"Smilo-blackbox/src/server/encoding"
	"Smilo-blackbox/src/server/syncpeer"
	"Smilo-blackbox/src/utils"
)

// maxKeyedPushSize is the most bytes of the body of a push with a key.
const maxKeyedPushSize = 1 << 20

// keyedPushMu makes the check of a stored payload and its replacement one step: two pushes for a key do not both pass.
var keyedPushMu sync.Mutex

// opensWithAKeyOfThisVault reports whether one of the keys of this vault reads the payload.
func opensWithAKeyOfThisVault(e *encoding.EncodedPayloadData) bool {
	for _, key := range crypt.GetPublicKeys() {
		if len(e.Decode(key)) > 0 {
			return true
		}
	}
	return false
}

// pushKeyed stores a payload which comes with the key of a raw transaction (header c11n-key): the key is the RawKey of
// the payload, which does not depend on the boxes of the recipients, so the payload of a /sendsignedtx has the key of the
// /storeraw before it. The payload is stored only if it is what its key says and one of the keys of this vault reads it,
// and a payload which is already stored under the key stays when it is readable too: a peer which has the cipher text of
// a transaction can not take its key from a party by pushing boxes which the party can not open.
func pushKeyed(w http.ResponseWriter, r *http.Request, encodedKey string, payload []byte) {
	key, err := base64.StdEncoding.DecodeString(encodedKey)
	if err != nil {
		requestError(w, http.StatusBadRequest, fmt.Sprintf("Invalid request: %s, c11n-key header (%s) is not a valid key.", r.URL, encodedKey))
		return
	}
	e := encoding.Deserialize(payload)
	if !e.WellFormed() || !bytes.Equal(e.RawKey(), key) {
		requestError(w, http.StatusBadRequest, fmt.Sprintf("Invalid request: %s, the key is not the key of the payload.", r.URL))
		return
	}
	if !opensWithAKeyOfThisVault(e) {
		requestError(w, http.StatusBadRequest, fmt.Sprintf("Invalid request: %s, no key of this vault reads the payload.", r.URL))
		return
	}

	keyedPushMu.Lock()
	defer keyedPushMu.Unlock()
	if old, err := types.FindEncryptedTransaction(key); err == nil && old != nil {
		if kept := encoding.Deserialize(old.EncodedPayload); opensWithAKeyOfThisVault(kept) {
			writeKey(w, key)
			return
		}
	}
	if err := types.CreateEncryptedTransaction(key, payload, time.Now()).Save(); err != nil {
		log.WithError(err).Error("Could not save the payload of a raw transaction")
		requestError(w, http.StatusInternalServerError, "Error saving encrypted transaction.")
		return
	}
	writeKey(w, key)
}

func writeKey(w http.ResponseWriter, key []byte) {
	w.WriteHeader(http.StatusCreated)
	if _, err := w.Write([]byte(base64.StdEncoding.EncodeToString(key))); err != nil {
		log.WithError(err).Error("Could not w.Write the key")
	}
}

// pushKeyedTransaction sends the payload of a raw transaction to a recipient with its key. The recipient has to answer
// with the key: a vault of an older release stores the payload under the hash of all of it and answers that.
func pushKeyedTransaction(key []byte, encodedPayload []byte, recipient []byte) error {
	url, err := syncpeer.GetPeerURL(recipient)
	if err != nil {
		return err
	}
	encodedKey := base64.StdEncoding.EncodeToString(key)
	req, err := http.NewRequest("POST", url+"/push", bytes.NewBuffer([]byte(base64.StdEncoding.EncodeToString(encodedPayload))))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set(utils.HeaderKey, encodedKey)
	response, err := syncpeer.GetHTTPClient().Do(req) //nolint:bodyclose
	if err != nil {
		return err
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			log.WithError(err).Error("Could not response.Body.Close()")
		}
	}()
	answer, err := ioutil.ReadAll(io.LimitReader(response.Body, 4096))
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusCreated || string(answer) != encodedKey {
		return fmt.Errorf("the recipient did not keep the payload under its key: status %d, answer %q", response.StatusCode, answer)
	}
	return nil
}
