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
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"Smilo-blackbox/src/data/types"

	"Smilo-blackbox/src/server/encoding"

	"io/ioutil"

	"github.com/gorilla/mux"

	"Smilo-blackbox/src/crypt"
	"Smilo-blackbox/src/utils"
)

// SendRaw It receives headers "c11n-from" and "c11n-to", payload body and returns Status Code 200 and encoded key plain text.
func SendRaw(w http.ResponseWriter, r *http.Request) {
	var fromEncoded []byte
	var err error

	from := r.Header.Get(utils.HeaderFrom)
	to := r.Header.Get(utils.HeaderTo)

	if to == "" {
		message := fmt.Sprintf("Invalid request: %s, invalid headers. to:%s", r.URL, to)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}

	if from != "" {
		fromEncoded, err = base64.StdEncoding.DecodeString(from)
		if err != nil {
			message := fmt.Sprintf("Invalid request: %s, c11n-from header (%s) is not a valid key.", r.URL, from)
			log.Error(message)
			requestError(w, http.StatusBadRequest, message)
			return
		}
	} else {
		//use default
		defaultPubKey := base64.StdEncoding.EncodeToString(crypt.GetPublicKeys()[0])
		fromEncoded, err = base64.StdEncoding.DecodeString(defaultPubKey)
		log.WithField("defaultPubKey", defaultPubKey).Info("Request from NOT filled, will use default PubKey")
		if err != nil {
			message := fmt.Sprintf("Invalid request: %s, c11n-from header (%s) is not a valid key.", r.URL, from)
			log.Error(message)
			requestError(w, http.StatusBadRequest, message)
			return
		}
	}

	encodedRecipients := strings.Split(to, ",")
	var errors []string
	var recipients = make([][]byte, len(encodedRecipients))
	for i := 0; i < len(encodedRecipients); i++ {
		decodedValue, err := base64.StdEncoding.DecodeString(encodedRecipients[i])
		if err != nil {
			errors = append(errors, fmt.Sprintf("c11n-to header (%s) is not a valid key", encodedRecipients[i]))
		}
		recipients[i] = decodedValue
	}
	if len(errors) > 0 {
		message := fmt.Sprintf("Invalid request: %s, %s.", r.URL, strings.Join(errors, ", "))
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}
	encPayload, err := ioutil.ReadAll(r.Body)
	defer func() {
		err := r.Body.Close()
		if err != nil {
			log.WithError(err).Error("Could not r.Body.Close()")
		}
	}()
	if err != nil || encPayload == nil {
		message := fmt.Sprintf("Invalid request: %s, missing payload, err: %s", r.URL, err)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}

	dbuf := make([]byte, base64.StdEncoding.DecodedLen(len(encPayload)))
	n, err := base64.StdEncoding.Decode(dbuf, encPayload)
	if err != nil {
		message := fmt.Sprintf("Invalid request: %s, error decoding payload: (%s), %s", r.URL, encPayload, err)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}

	payload := dbuf[:n]
	if len(payload) == 0 {
		message := fmt.Sprintf("Invalid request: %s, len of payload after decode is zero: (%s), %s", r.URL, encPayload, err)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
	}

	encTrans, err := createNewEncodedTransaction(w, r, payload, fromEncoded, recipients)

	if err == nil {
		txEncoded := base64.StdEncoding.EncodeToString(encTrans.Hash)
		log.WithField("txEncoded", txEncoded).Info("Created transaction, ")
		_, err = w.Write([]byte(txEncoded))
		if err == nil {
			w.Header().Set("Content-Type", "text/plain")
			return
		}
		log.WithError(err).Error("Could not w.Write")
	}

	requestError(w, http.StatusInternalServerError, err.Error())
}

// Send It receives json SendRequest with from, to and payload, returns Status Code 200 and json KeyJSON with encoded key.
func Send(w http.ResponseWriter, r *http.Request) {
	var sendReq SendRequest
	err := json.NewDecoder(r.Body).Decode(&sendReq)
	defer func() {
		err := r.Body.Close()
		if err != nil {
			log.WithError(err).Error("Could not r.Body.Close")
		}
	}()
	if err != nil {
		message := fmt.Sprintf("Invalid request: %s, error: %s", r.URL, err)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}

	payload, sender, recipients, msgs := sendReq.Parse()

	if len(msgs) > 0 {
		message := fmt.Sprintf("Invalid request: %s %s", r.URL, strings.Join(msgs, "\n"))
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}

	encTrans, err := createNewEncodedTransaction(w, r, payload, sender, recipients)

	if err == nil {
		sendResp := KeyJSON{Key: base64.StdEncoding.EncodeToString(encTrans.Hash)}
		err = json.NewEncoder(w).Encode(sendResp)
		if err == nil {
			w.Header().Set("Content-Type", "application/json")
			return
		}
		log.WithError(err).Error("Could not json.NewEncoder")
	}

	requestError(w, http.StatusInternalServerError, err.Error())
}

// SendSignedTx It receives header "c11n-to" and the key of a stored raw transaction (base64, the body) and returns Status Code 200 and the RawKey of the payload which the recipients got. It opens the stored payload and makes one with the same sender, cipher text and nonce (so the same RawKey), with a box for this vault and one for each recipient; it keeps it under the RawKey and pushes it to every recipient with the header "c11n-key", and a recipient which does not answer that key (a vault older than v2.0.2 answers another hash) is an error: Status Code 417. A stored payload whose key is not its RawKey (stored by a release before v2.0.2) is refused with 400 before anything is sent, and so is one with more than 1024 recipients.
func SendSignedTx(w http.ResponseWriter, r *http.Request) {
	var err error

	to := r.Header.Get(utils.HeaderTo)

	if to == "" {
		message := fmt.Sprintf("Invalid request: %s, invalid headers. to:%s", r.URL, to)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}

	recipients, errors := splitToString(to)
	if len(errors) > 0 {
		message := fmt.Sprintf("Invalid request: %s, %s.", r.URL, strings.Join(errors, ", "))
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}

	encodedHash, err := ioutil.ReadAll(r.Body)
	defer func() {
		err := r.Body.Close()
		if err != nil {
			log.WithError(err).Error("Could not r.Body.Close()")
		}
	}()
	if err != nil || encodedHash == nil {
		message := fmt.Sprintf("Invalid request: %s, missing transaction hash, err: %s", r.URL, err)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}

	key, err := base64.StdEncoding.DecodeString(string(encodedHash))
	if err != nil {
		message := fmt.Sprintf("Invalid request: %s, hash value (%s) is not a valid key.", r.URL, encodedHash)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}

	encRawTrans, err := types.FindEncryptedRawTransaction(key)
	if err != nil || encRawTrans == nil {
		message := fmt.Sprintf("Raw Transaction key: %s not found", hex.EncodeToString(key))
		log.Error(message)
		requestError(w, http.StatusNotFound, message)
		return
	}

	// The payload of the recipients is the stored one with their boxes: the same cipher text and nonce, so the same key
	// as the one which /storeraw gave and the transaction holds. (It was made again with a new master key, so it had
	// another hash, which no transaction held.)
	own := crypt.GetPublicKeys()[0]
	encPayload, err := encoding.ReEncodeRaw(encoding.Deserialize(encRawTrans.EncodedPayload), own, own, recipients)
	if err != nil {
		message := fmt.Sprintf("Error Encoding Payload on Request: url: %s, err: %s", r.URL, err)
		log.Error(message)
		requestError(w, http.StatusInternalServerError, message)
		return
	}
	rawKey := encPayload.RawKey()
	if !bytes.Equal(rawKey, key) {
		// a record of /storeraw of a vault before v2.0.2 is under the hash of all of its payload: the recipients would get
		// the payload under another key than the one which the transaction holds
		message := fmt.Sprintf("Raw Transaction key: %s is not the key of its payload (stored by a release before v2.0.2): store the payload again", hex.EncodeToString(key))
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}
	if !encPayload.WellFormed() {
		message := fmt.Sprintf("Too many recipients: a payload has at most %d boxes", encoding.MaxBoxes)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}
	serialized := *encPayload.Serialize()
	// this vault reads it back (the node asks for it when it runs the transaction)
	if err = types.CreateEncryptedTransaction(rawKey, serialized, time.Now()).Save(); err != nil {
		message := "Error saving encrypted transaction."
		log.WithError(err).Error(message)
		requestError(w, http.StatusInternalServerError, message)
		return
	}
	var failed []string
	for _, recipient := range recipients {
		if err = pushKeyedTransaction(rawKey, serialized, recipient); err != nil {
			log.WithError(err).Errorf("Failed to push to %s", base64.StdEncoding.EncodeToString(recipient))
			failed = append(failed, base64.StdEncoding.EncodeToString(recipient))
		}
	}
	if len(failed) > 0 {
		requestError(w, http.StatusExpectationFailed, "Unable to find peers for: "+strings.Join(failed, ","))
		return
	}

	txEncoded := base64.StdEncoding.EncodeToString(rawKey)
	log.WithField("txEncoded", txEncoded).Info("Created transaction, ")
	w.Header().Set("Content-Type", "text/plain")
	if _, err = w.Write([]byte(txEncoded)); err != nil {
		log.WithError(err).Error("Could not w.Write")
	}
}

func splitToString(to string) ([][]byte, []string) {
	encodedRecipients := strings.Split(to, ",")
	var errors []string
	var recipients = make([][]byte, len(encodedRecipients))
	for i := 0; i < len(encodedRecipients); i++ {
		decodedValue, err := base64.StdEncoding.DecodeString(encodedRecipients[i])
		if err != nil {
			errors = append(errors, fmt.Sprintf("c11n-to header (%s) is not a valid key", encodedRecipients[i]))
		}
		recipients[i] = decodedValue
	}
	return recipients, errors
}

func createNewEncodedTransaction(w http.ResponseWriter, r *http.Request, payload []byte, fromEncoded []byte, recipients [][]byte) (*types.EncryptedTransaction, error) {
	encPayload, err := encoding.EncodePayloadData(payload, fromEncoded, recipients)
	if err != nil {
		message := fmt.Sprintf("Error Encoding Payload on Request: url: %s, err: %s", r.URL, err)
		log.Error(message)
		requestError(w, http.StatusInternalServerError, message)
		return nil, err
	}
	encTrans := types.NewEncryptedTransaction(*encPayload.Serialize())
	err = encTrans.Save()
	if err != nil {
		message := "Error saving encrypted transaction."
		log.Error(message)
		requestError(w, http.StatusInternalServerError, message)
		return nil, err
	}
	failed := pushToAllRecipients(recipients, encTrans)
	if len(failed) > 0 {
		// TODO: Think about a retry queue, it will be useful for mobile blackboxes
		msg := "Unable to find peers for: " + strings.Join(failed, ",")
		requestError(w, http.StatusExpectationFailed, msg)
		return nil, errors.New(msg)
	}
	return encTrans, nil
}

func pushToAllRecipients(recipients [][]byte, encTrans *types.EncryptedTransaction) []string {
	failedRecipients := make([]string, 0, len(recipients))
	for _, recipient := range recipients {
		err := PushTransactionForOtherNodes(*encTrans, recipient)
		if err != nil {
			failedRecipients = append(failedRecipients, base64.StdEncoding.EncodeToString(recipient))
		}
	}
	return failedRecipients
}

// Receive is a Deprecated API
// It receives a ReceiveRequest json with an encoded key (hash) and to values, returns decrypted payload
func Receive(w http.ResponseWriter, r *http.Request) {
	var receiveReq ReceiveRequest
	err := json.NewDecoder(r.Body).Decode(&receiveReq)
	defer func() {
		err := r.Body.Close()
		if err != nil {
			log.WithError(err).Error("Could not r.Body.Close()")
		}
	}()
	if err != nil {
		message := fmt.Sprintf("Invalid request: %s, error: %s", r.URL, err)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}

	key, to, msgs := receiveReq.Parse()

	if len(msgs) > 0 {
		message := fmt.Sprintf("Invalid request: %s %s", r.URL, strings.Join(msgs, "\n"))
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}

	RetrieveJSONPayload(w, r, key, to)

}

// TransactionGet it receives a GET request with a hash on path and query var "to" with encoded hash and to, returns decrypted payload
func TransactionGet(w http.ResponseWriter, r *http.Request) {
	params := mux.Vars(r)
	err := r.ParseForm()
	if err != nil {
		log.WithError(err).Error("Could not ParseForm")
		return
	}
	encodedTo := r.Form.Get("to")
	hash := params["hash"]
	if hash == "" || encodedTo == "" {
		message := fmt.Sprintf("Invalid request: %s, invalid query.", r.URL)
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}
	var errors []string
	key, err := base64.URLEncoding.DecodeString(hash)
	if err != nil {
		errors = append(errors, "Invalid hash value.")
	}
	to, err2 := base64.URLEncoding.DecodeString(encodedTo)
	if err2 != nil {
		errors = append(errors, "Invalid reciepient(to) value.")
	}

	if len(errors) > 0 {
		message := fmt.Sprintf("Invalid request: %s %s", r.URL, strings.Join(errors, "\n"))
		log.Error(message)
		requestError(w, http.StatusBadRequest, message)
		return
	}

	RetrieveJSONPayload(w, r, key, to)

}
