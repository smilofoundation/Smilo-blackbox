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

package server

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"io/ioutil"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/twystd/tweetnacl-go"

	"Smilo-blackbox/src/crypt"
	"Smilo-blackbox/src/data/types"
	"Smilo-blackbox/src/server/encoding"
	"Smilo-blackbox/src/server/syncpeer"
	"Smilo-blackbox/src/utils"
)

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func serve(t *testing.T, public bool, method, path string, body string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	pub, priv := InitRouting()
	router := priv
	if public {
		router = pub
	}
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range header {
		req.Header.Set(k, v[0]) // the canonical form of the name, as a server reads it
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// a payload which the key of this vault opens: from this vault to this vault, with a box for each of the recipients
func rawPayloadForThisVault(t *testing.T, text string) *encoding.EncodedPayloadData {
	t.Helper()
	own := crypt.GetPublicKeys()[0]
	raw, err := encoding.EncodePayloadData([]byte(text), own, [][]byte{own})
	require.NoError(t, err)
	return raw
}

// A peer which is not this vault, its public key is its url: the tests answer for it (server_hack_test.go).
var peerKey = func() []byte {
	k, _ := base64.StdEncoding.DecodeString("OeVDzTdR95fhLKIgpBLxqdDNXYzgozgi7dnnS125A3w=")
	return k
}()

func TestStoreRawAnswersTheKeyWhichDoesNotDependOnTheRecipients(t *testing.T) {
	own := crypt.GetPublicKeys()[0]
	body := `{"payload":"` + b64([]byte("raw payload one")) + `","from":"` + b64(own) + `"}`
	// the public API (the clients) and the private one (the node, over its socket)
	for _, public := range []bool{true, false} {
		rec := serve(t, public, "POST", "/storeraw", body, nil)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		key := keyOf(t, rec.Body.String())
		stored, err := types.FindEncryptedRawTransaction(key)
		require.NoError(t, err)
		require.Equal(t, key, stored.Hash)
		require.Equal(t, key, encoding.Deserialize(stored.EncodedPayload).RawKey(), "the key is the RawKey of what is stored")
	}
}

func keyOf(t *testing.T, answer string) []byte {
	t.Helper()
	var decoded struct{ Key string }
	require.NoError(t, json.Unmarshal([]byte(answer), &decoded))
	key, err := base64.StdEncoding.DecodeString(decoded.Key)
	require.NoError(t, err)
	return key
}

// The whole of a raw send: the key of /storeraw is the key of the payload of the recipients, the sending vault reads it back
// with its own key, and the peer got it under that key.
func TestSendSignedTxKeepsTheKeyOfTheStoredPayload(t *testing.T) {
	own := crypt.GetPublicKeys()[0]
	rec := serve(t, true, "POST", "/storeraw", `{"payload":"`+b64([]byte("raw payload two"))+`","from":"`+b64(own)+`"}`, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	key := keyOf(t, rec.Body.String())

	var pushed []byte
	restore := answerPeerWith(func(req *http.Request) (*http.Response, error) {
		body, _ := ioutil.ReadAll(req.Body)
		pushed = body
		return peerResponse(http.StatusCreated, req.Header.Get(utils.HeaderKey)), nil
	})
	defer restore()

	rec = serve(t, false, "POST", "/sendsignedtx", b64(key), http.Header{utils.HeaderTo: []string{b64(peerKey)}})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, b64(key), rec.Body.String(), "the key which was asked for is the one answered")

	// this vault reads it back with its own key
	sent, err := types.FindEncryptedTransaction(key)
	require.NoError(t, err)
	require.Equal(t, []byte("raw payload two"), encoding.Deserialize(sent.EncodedPayload).Decode(own))
	// and the peer was sent the same payload with a box for it
	got, err := base64.StdEncoding.DecodeString(string(pushed))
	require.NoError(t, err)
	require.Equal(t, sent.EncodedPayload, got)
	e := encoding.Deserialize(got)
	require.Equal(t, key, e.RawKey())
	require.Len(t, e.RecipientList, 2, "a box for this vault and one for the peer")
}

func TestSendSignedTxFailsWhenARecipientDoesNotKeepTheKey(t *testing.T) {
	own := crypt.GetPublicKeys()[0]
	rec := serve(t, true, "POST", "/storeraw", `{"payload":"`+b64([]byte("raw payload three"))+`","from":"`+b64(own)+`"}`, nil)
	key := keyOf(t, rec.Body.String())

	for name, answer := range map[string]*http.Response{
		"an old vault answers the hash of all of it": peerResponse(http.StatusCreated, b64([]byte("another hash"))),
		"a refusal":                            peerResponse(http.StatusBadRequest, "no key reads it"),
		"an answer which is not a created one": peerResponse(http.StatusOK, b64(key)),
	} {
		answer := answer
		restore := answerPeerWith(func(req *http.Request) (*http.Response, error) { return answer, nil })
		rec = serve(t, false, "POST", "/sendsignedtx", b64(key), http.Header{utils.HeaderTo: []string{b64(peerKey)}})
		restore()
		require.Equal(t, http.StatusExpectationFailed, rec.Code, name)
	}
}

// A stored raw transaction of before: its key is the hash of all of it, the key of the payload of the recipients is another. The
// recipients would get the payload under a key which the transaction does not hold, so nothing is sent.
func TestSendSignedTxOfAnOldRawTransactionIsRefused(t *testing.T) {
	raw := rawPayloadForThisVault(t, "old raw")
	old := types.NewEncryptedRawTransaction(*raw.Serialize(), raw.Sender)
	require.NoError(t, old.Save())
	pushes := 0
	restore := answerPeerWith(func(req *http.Request) (*http.Response, error) {
		pushes++
		return peerResponse(http.StatusCreated, req.Header.Get(utils.HeaderKey)), nil
	})
	defer restore()
	rec := serve(t, false, "POST", "/sendsignedtx", b64(old.Hash), http.Header{utils.HeaderTo: []string{b64(peerKey)}})
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "store the payload again")
	require.Equal(t, 0, pushes)
	_, err := types.FindEncryptedTransaction(raw.RawKey())
	require.Error(t, err, "nothing was kept for the key of the payload either")
}

func TestSendSignedTxWithTooManyRecipients(t *testing.T) {
	own := crypt.GetPublicKeys()[0]
	rec := serve(t, true, "POST", "/storeraw", `{"payload":"`+b64([]byte("raw payload five"))+`","from":"`+b64(own)+`"}`, nil)
	key := keyOf(t, rec.Body.String())
	var to []string
	for i := 0; i < encoding.MaxBoxes; i++ { // with the box of this vault one more than a payload may have
		to = append(to, b64(bytes.Repeat([]byte{byte(i), byte(i >> 8)}, 16)))
	}
	pushes := 0
	restore := answerPeerWith(func(req *http.Request) (*http.Response, error) {
		pushes++
		return peerResponse(http.StatusCreated, req.Header.Get(utils.HeaderKey)), nil
	})
	defer restore()
	rec = serve(t, false, "POST", "/sendsignedtx", b64(key), http.Header{utils.HeaderTo: []string{strings.Join(to, ",")}})
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.Equal(t, 0, pushes)
}

func TestStoreRawRefusesAnEmptyPayload(t *testing.T) {
	own := crypt.GetPublicKeys()[0]
	rec := serve(t, true, "POST", "/storeraw", `{"payload":"","from":"`+b64(own)+`"}`, nil)
	require.Equal(t, http.StatusBadRequest, rec.Code)
}

// A push without the key is what it was: a read error of its body does not make it another answer.
func TestPushWithoutAKeyIsAsItWas(t *testing.T) {
	_, public := InitRouting()
	_ = public
	pub, _ := InitRouting()
	req := httptest.NewRequest("POST", "/push", errReader{})
	rec := httptest.NewRecorder()
	pub.ServeHTTP(rec, req)
	require.NotEqual(t, http.StatusRequestEntityTooLarge, rec.Code)
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestSendSignedTxUnknownKeyAndBadBody(t *testing.T) {
	rec := serve(t, false, "POST", "/sendsignedtx", b64(bytes.Repeat([]byte{9}, 64)), http.Header{utils.HeaderTo: []string{b64(peerKey)}})
	require.Equal(t, http.StatusNotFound, rec.Code)
	// the bytes of the key, not base64 of it (what a node did before)
	rec = serve(t, false, "POST", "/sendsignedtx", string(bytes.Repeat([]byte{0xfe}, 64)), http.Header{utils.HeaderTo: []string{b64(peerKey)}})
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "not a valid key")
}

func keyedPush(t *testing.T, key []byte, payload []byte) *httptest.ResponseRecorder {
	return serve(t, true, "POST", "/push", b64(payload), http.Header{utils.HeaderKey: []string{b64(key)}})
}

func TestPushWithAKeyStoresTheRawPayloadUnderIt(t *testing.T) {
	own := crypt.GetPublicKeys()[0]
	raw := rawPayloadForThisVault(t, "pushed one")
	e, err := encoding.ReEncodeRaw(raw, own, own, [][]byte{own})
	require.NoError(t, err)
	key := e.RawKey()

	rec := keyedPush(t, key, *e.Serialize())
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	require.Equal(t, b64(key), rec.Body.String())
	stored, err := types.FindEncryptedTransaction(key)
	require.NoError(t, err)
	require.Equal(t, []byte("pushed one"), encoding.Deserialize(stored.EncodedPayload).Decode(own))
	// and not under the hash of all of it
	whole := types.NewEncryptedTransaction(*e.Serialize())
	_, err = types.FindEncryptedTransaction(whole.Hash)
	require.Error(t, err)
}

func TestPushWithAKeyRefusesWhatIsNotWhatItsKeySays(t *testing.T) {
	own := crypt.GetPublicKeys()[0]
	raw := rawPayloadForThisVault(t, "pushed two")
	good, _ := encoding.ReEncodeRaw(raw, own, own, [][]byte{own})

	// a key which is not the key of the payload
	other := rawPayloadForThisVault(t, "pushed other")
	require.Equal(t, http.StatusBadRequest, keyedPush(t, other.RawKey(), *good.Serialize()).Code)
	// a key which is not even a key
	rec := serve(t, true, "POST", "/push", b64(*good.Serialize()), http.Header{utils.HeaderKey: []string{"%%%"}})
	require.Equal(t, http.StatusBadRequest, rec.Code)
	// the fields of the wrong size
	short := *good
	short.Nonce = short.Nonce[:3]
	require.Equal(t, http.StatusBadRequest, keyedPush(t, short.RawKey(), *short.Serialize()).Code)
	empty := encoding.EncodedPayloadData{}
	require.Equal(t, http.StatusBadRequest, keyedPush(t, empty.RawKey(), *empty.Serialize()).Code)
	// no key of this vault reads it: the boxes are for a key which is not here
	foreign, err := tweetnacl.CryptoBoxKeyPair()
	require.NoError(t, err)
	unreadable, err := encoding.ReEncodeRaw(raw, own, own, [][]byte{foreign.PublicKey})
	require.NoError(t, err)
	unreadable.RecipientList = unreadable.RecipientList[1:] // without the box of this vault
	require.Equal(t, http.StatusBadRequest, keyedPush(t, unreadable.RawKey(), *unreadable.Serialize()).Code)
	_, err = types.FindEncryptedTransaction(good.RawKey())
	require.Error(t, err, "nothing was stored")
	// too large
	big := bytes.Repeat([]byte{1}, 2<<20)
	rec = serve(t, true, "POST", "/push", b64(big), http.Header{utils.HeaderKey: []string{b64(good.RawKey())}})
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
}

// Whoever has the cipher text of a transaction knows its key. A payload which this vault can not read does not take the
// place of one which it can, and takes the place of one which it can not read.
func TestPushWithAKeyKeepsAReadablePayloadAndRepairsAnUnreadableOne(t *testing.T) {
	own := crypt.GetPublicKeys()[0]
	raw := rawPayloadForThisVault(t, "pushed three")
	first, _ := encoding.ReEncodeRaw(raw, own, own, [][]byte{own})
	key := first.RawKey()

	// an unreadable record is under the key (what a hostile peer could have left): the readable payload replaces it
	foreign, _ := tweetnacl.CryptoBoxKeyPair()
	hostile, _ := encoding.ReEncodeRaw(raw, own, own, [][]byte{foreign.PublicKey})
	hostile.RecipientList = hostile.RecipientList[1:]
	require.Equal(t, key, hostile.RawKey())
	require.NoError(t, types.CreateEncryptedTransaction(key, *hostile.Serialize(), time.Now()).Save())

	require.Equal(t, http.StatusCreated, keyedPush(t, key, *first.Serialize()).Code)
	stored, _ := types.FindEncryptedTransaction(key)
	require.Equal(t, *first.Serialize(), stored.EncodedPayload, "the readable payload replaced the unreadable one")

	// a second readable one (another set of boxes): the first stays
	second, _ := encoding.ReEncodeRaw(raw, own, own, [][]byte{own, foreign.PublicKey})
	require.NotEqual(t, *first.Serialize(), *second.Serialize())
	rec := keyedPush(t, key, *second.Serialize())
	require.Equal(t, http.StatusCreated, rec.Code)
	require.Equal(t, b64(key), rec.Body.String())
	stored, _ = types.FindEncryptedTransaction(key)
	require.Equal(t, *first.Serialize(), stored.EncodedPayload, "a stored payload which reads stays")
}

func peerResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: ioutil.NopCloser(bytes.NewBufferString(body))}
}

// answerPeerWith replaces how the vault of the test reaches http://test (the peer of server_hack_test.go).
func answerPeerWith(answer func(req *http.Request) (*http.Response, error)) (restore func()) {
	client := syncpeer.GetHTTPClient()
	before := client.RequestResponseFunction
	client.RequestResponseFunction = func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.String(), "http://test") {
			return answer(req)
		}
		return before(req)
	}
	return func() { client.RequestResponseFunction = before }
}
