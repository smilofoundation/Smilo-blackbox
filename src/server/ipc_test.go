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
	"context"
	"fmt"
	"io/ioutil"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"Smilo-blackbox/src/server/config"
	"Smilo-blackbox/src/utils"
)

// The socket has to be there once the server has started, and has to stay. It
// used to be removed by a deferred call whenever that ran after the socket was
// made, and the server ran on without it.
func TestIPCSocketStays(t *testing.T) {
	dir, err := ioutil.TempDir("", "ipc")
	require.NoError(t, err)
	defer os.RemoveAll(dir)

	for i := 0; i < 100; i++ {
		// the directory of the socket doesn't exist the first time
		socket := filepath.Join(dir, "sub", fmt.Sprintf("%d.ipc", i%2))
		priv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("up"))
		})}
		require.NoError(t, startIPC(priv, socket), "start %d", i)

		_, err := os.Stat(socket)
		require.NoError(t, err, "no socket right after start %d", i)

		client := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
		}}
		response, err := client.Get("http://ipc/")
		require.NoError(t, err, "start %d", i)
		body, err := ioutil.ReadAll(response.Body)
		require.NoError(t, err)
		require.NoError(t, response.Body.Close())
		assert.Equal(t, "up", string(body))

		require.NoError(t, priv.Close())
	}
}

// A socket left behind, as by a killed process, does not stop the next start.
func TestIPCSocketLeftBehind(t *testing.T) {
	dir, err := ioutil.TempDir("", "ipc")
	require.NoError(t, err)
	defer os.RemoveAll(dir)

	socket := filepath.Join(dir, "left.ipc")
	require.NoError(t, ioutil.WriteFile(socket, nil, 0600))

	priv := &http.Server{}
	require.NoError(t, startIPC(priv, socket))
	defer priv.Close()
	info, err := os.Stat(socket)
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&os.ModeSocket)
}

// The server the other tests use has its socket.
func TestStartServerLeavesItsSocket(t *testing.T) {
	socket := utils.BuildFilename(config.Socket.Value)
	assert.Eventually(t, func() bool {
		info, err := os.Stat(socket)
		return err == nil && info.Mode()&os.ModeSocket != 0
	}, 10*time.Second, 50*time.Millisecond, "no socket at %s", socket)
}
