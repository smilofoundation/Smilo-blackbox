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
	"encoding/json"
	"fmt"
	"io/ioutil"
	"net/http"

	"Smilo-blackbox/src/data/types"

	"encoding/base64"
	"strings"

	"Smilo-blackbox/src/server/encoding"

	"github.com/gorilla/mux"

	"Smilo-blackbox/src/crypt"
	"Smilo-blackbox/src/server/syncpeer"
	"Smilo-blackbox/src/utils"
)

// GetPartyInfo It receives a POST request with a json containing url and key, returns local publicKeys and a proof that private key is known.
func GetPartyInfo(w http.ResponseWriter, r *http.Request) {
	var jsonReq syncpeer.PartyInfoRequest
	body, err := ioutil.ReadAll(r.Body)
	if err != nil {
		message := fmt.Sprintf("Invalid request: %s, error (%s) reading json.", r.URL, err)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}
	defer func() {
		err := r.Body.Close()
		if err != nil {
			log.WithError(err).Error("Could not r.Body.Close")
		}
	}()
	err = json.Unmarshal(body, &jsonReq)
	if err != nil {
		message := fmt.Sprintf("Invalid request: %s, error (%s) decoding json.", r.URL, err)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}
	key, err := base64.StdEncoding.DecodeString(jsonReq.SenderKey)
	if err != nil {
		message := fmt.Sprintf("Invalid request: %s, error (%s) decoding sender public key.", r.URL, err)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}
	nonce, err := base64.StdEncoding.DecodeString(jsonReq.SenderNonce)
	if err != nil {
		message := fmt.Sprintf("Invalid request: %s, error (%s) decoding sender nonce.", r.URL, err)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}
	publicKeys := crypt.GetPublicKeys()
	responseJSON := syncpeer.PartyInfoResponse{PublicKeys: make([]syncpeer.ProvenPublicKey, 0, len(publicKeys)), PeerURLs: syncpeer.GetPeers()}
	for _, pubkey := range publicKeys {
		sharedKey := crypt.ComputeSharedKey(crypt.GetPrivateKey(pubkey), key)
		randomPayload, err := crypt.NewRandomKey()
		if err != nil {
			continue
		}
		responseJSON.PublicKeys = append(responseJSON.PublicKeys, syncpeer.ProvenPublicKey{Key: base64.StdEncoding.EncodeToString(pubkey), Proof: base64.StdEncoding.EncodeToString(crypt.EncryptPayload(sharedKey, randomPayload, nonce))})
	}
	err = json.NewEncoder(w).Encode(responseJSON)
	if err != nil {
		log.WithError(err).Error("Could not json.NewEncoder(w).Encode")
	}
	w.Header().Set("Content-Type", "application/json")
	syncpeer.PeerAdd(jsonReq.SenderURL)
}

// Push It receives a POST request with a payload and returns Status Code 201 with a payload generated hash, on error returns Status Code 500. With the header "c11n-key" (the payload of a raw transaction, from /sendsignedtx) the payload is kept under that key, which has to be the RawKey of the payload; a payload which no key of this vault opens, or which is not well formed (a box is 48 bytes, at most 1024 of them), is refused with Status Code 400, one above 1 MiB with 413. The answer is the key.
func Push(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if rec := recover(); rec != nil {
			message := "Cannot deserialize payload."
			log.Error(message)
			requestError(w, http.StatusInternalServerError, message)
		}
	}()
	if r.Header.Get(utils.HeaderKey) != "" {
		// a payload with a key is a raw transaction: the node which sends it keeps it to MaxPayloadSize of its private
		// transaction, and one with all the boxes of the recipients is not much more than that, base64 coded
		r.Body = http.MaxBytesReader(w, r.Body, maxKeyedPushSize)
	}
	encPayload, err := ioutil.ReadAll(r.Body)
	if err != nil {
		message := fmt.Sprintf("Invalid request: %s, error (%s) reading payload.", r.URL, err)
		log.Error(message)
		if r.Header.Get(utils.HeaderKey) != "" {
			requestError(w, http.StatusRequestEntityTooLarge, message)
		}
		return
	}
	defer func() {
		err := r.Body.Close()
		if err != nil {
			log.WithError(err).Error("Could not r.Body.Close")
		}
	}()
	if encPayload == nil {
		message := fmt.Sprintf("Invalid request: %s, missing payload.", r.URL)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}

	payload, err := base64.StdEncoding.DecodeString(string(encPayload))
	if err != nil {
		message := fmt.Sprintf("Invalid request: %s, error decoding payload: (%s), %s", r.URL, encPayload, err)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}

	if key := r.Header.Get(utils.HeaderKey); key != "" {
		pushKeyed(w, r, key, payload)
		return
	}

	encoding.Deserialize(payload)
	encTrans := types.NewEncryptedTransaction(payload)

	if encTrans == nil {
		message := "Cannot save transaction."
		log.Error(message)
		requestError(w, http.StatusInternalServerError, message)
		return
	}

	err = encTrans.Save()
	if err != nil {
		log.WithError(err).Error("Could not encTrans.Save")
	}
	w.WriteHeader(http.StatusCreated)
	_, err = w.Write([]byte(base64.StdEncoding.EncodeToString(encTrans.Hash)))
	if err != nil {
		log.WithError(err).Error("Could not w.Write encTrans")
	}
}

// ReceiveRaw Receive a GET request with header params c11n-key and c11n-to, return unencrypted payload
func ReceiveRaw(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get(utils.HeaderKey)
	to := r.Header.Get(utils.HeaderTo)

	if key == "" {
		message := fmt.Sprintf("Invalid request: %s, invalid headers. key: %s", r.URL, key)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}

	if to == "" {
		//use default
		defaultPubKey := base64.StdEncoding.EncodeToString(crypt.GetPublicKeys()[0])
		to = defaultPubKey
		log.WithField("defaultPubKey", defaultPubKey).Info("Request to NOT filled, will use default PubKey")
	}

	hash, err := base64.StdEncoding.DecodeString(key)
	if err != nil {
		message := fmt.Sprintf("Invalid request: %s, c11n-key header (%s) is not a valid key.", r.URL, key)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}
	public, err := base64.StdEncoding.DecodeString(to)
	if err != nil {
		message := fmt.Sprintf("Invalid request: %s, c11n-to header (%s) is not a valid key.", r.URL, to)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}

	payload := RetrieveAndDecryptPayload(w, r, hash, public)
	if payload != nil {
		log.Info("Found transaction! ", base64.StdEncoding.EncodeToString(payload))
		_, err = w.Write([]byte(base64.StdEncoding.EncodeToString(payload)))
		if err != nil {
			log.WithError(err).Error("Could not w.Write payload")
		}
	} else {
		log.WithField("key", key).WithField("hash", hash).WithField("public", public).
			Error("Could not find valid data for the request.")
	}

}

// Resend It receives a POST request with a json ResendRequest containing type (INDIVIDUAL, ALL), publicKey and key(for individual requests),
// it returns encoded payload for INDIVIDUAL or it does one push request for each payload and returns empty for type ALL.
func Resend(w http.ResponseWriter, r *http.Request) {
	var jsonReq ResendRequest
	body, err := ioutil.ReadAll(r.Body)
	if err != nil {
		message := fmt.Sprintf("Invalid request: %s, error (%s) reading json.", r.URL, err)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}
	defer func() {
		err := r.Body.Close()
		if err != nil {
			log.WithError(err).Error("Could not r.Body.Close")
		}
	}()
	err = json.Unmarshal(body, &jsonReq)
	if err != nil {
		message := fmt.Sprintf("Invalid request: %s, error (%s) decoding json.", r.URL, err)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}
	if strings.ToUpper(jsonReq.Type) == "INDIVIDUAL" {
		key, err := base64.StdEncoding.DecodeString(jsonReq.Key)
		if err != nil {
			message := fmt.Sprintf("Invalid request: %s, Key (%s) is not a valid BASE64 key.", r.URL, jsonReq.Key)
			log.WithError(err).Error(message)
			requestError(w, http.StatusBadRequest, message)
			return
		}
		encTrans, err := types.FindEncryptedTransaction(key)
		if err != nil {
			message := fmt.Sprintf("Invalid request: %s, error (%s) Finding Encrypted Transaction.", r.URL, err)
			log.WithError(err).Error(message)
			requestError(w, http.StatusBadRequest, message)
		}
		w.WriteHeader(http.StatusOK)
		_, err = w.Write([]byte(base64.StdEncoding.EncodeToString(encTrans.EncodedPayload)))
		if err != nil {
			log.WithError(err).Error("Could not w.Write EncodedPayload")
		}
	} else {
		if strings.ToUpper(jsonReq.Type) == "ALL" {
			//TODO Implement loop of push requests
			w.WriteHeader(http.StatusNoContent)
		} else {
			message := fmt.Sprintf("Invalid request: %s, Key (%s) is not a valid BASE64 key.", r.URL, jsonReq.Type)
			log.Error(message)
			requestError(w, http.StatusBadRequest, message)
		}
	}
}

// Delete Deprecated API
// It receives a POST request with a json containing a DeleteRequest with key and returns Status 200 if succeed, 404 otherwise.
func Delete(w http.ResponseWriter, r *http.Request) {
	var jsonReq KeyJSON
	body, err := ioutil.ReadAll(r.Body)
	if err != nil {
		message := fmt.Sprintf("Invalid request: %s, error (%s) reading json.", r.URL, err)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}
	defer func() {
		err := r.Body.Close()
		if err != nil {
			log.WithError(err).Error("Could not r.Body.Close")
		}
	}()
	err = json.Unmarshal(body, &jsonReq)
	if err != nil {
		message := fmt.Sprintf("Invalid request: %s, error (%s) decoding json.", r.URL, err)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}
	key, err := base64.StdEncoding.DecodeString(jsonReq.Key)
	if err != nil {
		message := fmt.Sprintf("Invalid request: %s, Key (%s) is not a valid BASE64 key.", r.URL, jsonReq.Key)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}
	encTrans, err := types.FindEncryptedTransaction(key)
	if encTrans == nil || err != nil {
		message := fmt.Sprintf("Transaction key: %s not found", jsonReq.Key)
		log.WithError(err).Error(message)
		requestError(w, http.StatusNotFound, message)
		return
	}
	err = encTrans.Delete()
	if err != nil {
		message := "Could not encTrans.Delete"
		log.WithError(err).Error(message)
		requestError(w, http.StatusNotFound, message)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, err = w.Write([]byte("Delete successful"))
	if err != nil {
		message := "Could not w.Write"
		log.WithError(err).Error(message)
		return
	}
}

// TransactionDelete It receives a DELETE request with a key on path string and returns 204 if succeed, 404 otherwise.
func TransactionDelete(w http.ResponseWriter, r *http.Request) {
	params := mux.Vars(r)
	key, err := base64.URLEncoding.DecodeString(params["key"])
	if err != nil || params["key"] == "" {
		message := fmt.Sprintf("Invalid request: %s, Key (%s) is not a valid BASE64 key.", r.URL, params["key"])
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}
	encTrans, err := types.FindEncryptedTransaction(key)
	if encTrans == nil || err != nil {
		message := fmt.Sprintf("Transaction key: %s not found", params["key"])
		log.WithError(err).Error(message)
		requestError(w, http.StatusNotFound, message)
		return
	}
	err = encTrans.Delete()
	if err != nil {
		log.WithError(err).Error("Could not encTrans.Delete")
	}
	w.WriteHeader(http.StatusNoContent)
}

// StoreRaw It receives a POST request with a payload and "from" and keeps the payload of a raw transaction. It answers the RawKey of the stored payload: the key does not depend on the recipients, which are not known yet, so it is the key which the recipients get the payload under (/sendsignedtx). On error returns Status Code 500; an empty payload is refused with 400. It is on the private API (the node, over its socket) and on the public one (clients).
func StoreRaw(w http.ResponseWriter, r *http.Request) {
	var jsonReq StoreRawRequest
	body, err := ioutil.ReadAll(r.Body)
	if err != nil {
		message := fmt.Sprintf("Invalid request: %s, error (%s) reading json.", r.URL, err)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}
	defer func() {
		err := r.Body.Close()
		if err != nil {
			log.WithError(err).Error("Could not r.Body.Close")
		}
	}()
	err = json.Unmarshal(body, &jsonReq)
	if err != nil {
		message := fmt.Sprintf("Invalid request: %s, error (%s) decoding json.", r.URL, err)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}

	payload, err := base64.StdEncoding.DecodeString(jsonReq.Payload)
	if err != nil {
		message := fmt.Sprintf("Invalid request: %s, error decoding payload: (%s), %s", r.URL, jsonReq.Payload, err)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}

	if len(payload) == 0 {
		// nothing to keep: and a payload which opens to nothing is not told from one which does not open
		message := fmt.Sprintf("Invalid request: %s, the payload is empty.", r.URL)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}

	from, err := base64.StdEncoding.DecodeString(jsonReq.From)
	if err != nil {
		message := fmt.Sprintf("Invalid request: %s, error decoding from: (%s), %s", r.URL, jsonReq.From, err)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}

	if len(from) <= 0 {
		from = crypt.GetPublicKeys()[0]
	}

	encRawTrans := createNewEncodedRawTransaction(w, r, payload, from)

	if encRawTrans == nil {
		message := "Cannot save raw transaction."
		log.Error(message)
		requestError(w, http.StatusInternalServerError, message)
		return
	}

	err = encRawTrans.Save()
	if err != nil {
		message := fmt.Sprintf("Error saving Raw transaction: %s", err)
		log.Error(message)
		requestError(w, http.StatusInternalServerError, message)
		return
	}
	sendResp := KeyJSON{Key: base64.StdEncoding.EncodeToString(encRawTrans.Hash)}
	err = json.NewEncoder(w).Encode(sendResp)
	if err != nil {
		message := fmt.Sprintf("Error encoding json: %s", err)
		log.Error(message)
		requestError(w, http.StatusInternalServerError, message)
		return
	}
	w.Header().Set("Content-Type", "application/json")

}

// ConfigPeersPut It receives a PUT request with a json containing a Peer url and returns Status Code 200.
func ConfigPeersPut(w http.ResponseWriter, r *http.Request) {
	jsonReq := PeerURL{}
	body, err := ioutil.ReadAll(r.Body)
	if err == nil {
		err = json.Unmarshal(body, &jsonReq)
	}
	if err != nil {
		message := fmt.Sprintf("Invalid request: %s, error (%s) decoding json.", r.URL, err)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}
	syncpeer.PeerAdd(jsonReq.URL)
	w.WriteHeader(http.StatusNoContent)
}

// ConfigPeersGet Receive a GET request with index on path and return Status Code 200 and Peer json containing url, Status Code 404 if not found.
func ConfigPeersGet(w http.ResponseWriter, r *http.Request) {
	params := mux.Vars(r)
	publicKey, err := base64.URLEncoding.DecodeString(params["index"])
	if err != nil {
		message := fmt.Sprintf("Invalid request: %s, Public Key (%s) is not a valid BASE64 key.", r.URL, params["index"])
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}
	url, err := syncpeer.GetPeerURL(publicKey)
	if err != nil {
		message := fmt.Sprintf("Public key: %s not found", params["index"])
		log.Error(message)
		requestError(w, http.StatusNotFound, message)
		return
	}
	jsonResponse := PeerURL{URL: url}
	out, err := json.Marshal(jsonResponse)
	if err != nil {
		message := "Could not marshal JSON"
		log.WithError(err).Error(message)
		requestError(w, http.StatusInternalServerError, message)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, err = w.Write(out)
	if err != nil {
		message := "Could not w.Write"
		log.WithError(err).Error("Could not w.Write")
		requestError(w, http.StatusInternalServerError, message)
		return
	}
}

// Metrics Receive a GET request and return Status Code 200 and server internal status information in plain text.
func Metrics(w http.ResponseWriter, r *http.Request) {
	//TODO:
}

func createNewEncodedRawTransaction(w http.ResponseWriter, r *http.Request, payload []byte, fromEncoded []byte) *types.EncryptedRawTransaction {
	recipients := make([][]byte, 1)
	recipients[0] = crypt.GetPublicKeys()[0]
	encPayload, err := encoding.EncodePayloadData(payload, fromEncoded, recipients)
	if err != nil {
		message := fmt.Sprintf("Error Encoding Payload on Request: url: %s, err: %s", r.URL, err)
		log.Error(message)
		requestError(w, http.StatusInternalServerError, message)
		return nil
	}
	// the key of a raw payload does not depend on its recipients: it is in the transaction which is signed before
	// they are known (SendSignedTx makes the payload which they get with the same key)
	encRawTrans := types.NewEncryptedRawTransactionWithKey(encPayload.RawKey(), *encPayload.Serialize(), encPayload.Sender)
	err = encRawTrans.Save()
	if err != nil {
		log.WithError(err).Error("Could not encRawTrans.Save()")
	}
	return encRawTrans
}
