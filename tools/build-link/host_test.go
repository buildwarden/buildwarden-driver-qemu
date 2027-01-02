//go:build darwin || linux

package main

import (
	"fmt"
	"net/http"
	"testing"
)

// The host's listeners answer, so that "carried" is an answer of the host's.
func TestListenersAnswer(t *testing.T) {
	l := &listeners{}
	defer l.close()
	port, err := l.listen([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", port))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != listenerStatus || len(l.seen()) != 1 {
		t.Errorf("status %d, hits %v", resp.StatusCode, l.seen())
	}
}
