package protocols

import (
	"strings"
	"testing"
)

func TestDeluxeRoomKeyboard(t *testing.T) {
	const enabled = "1234567890QWERTYUPASDFGHJKLXCVBNM"
	for _, key := range codeAlphabet {
		if !strings.ContainsRune(enabled, key) {
			t.Errorf("Deluxe disables room ID key %q", key)
		}
	}
}
