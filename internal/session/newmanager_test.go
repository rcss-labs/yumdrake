package session

import (
	"testing"
	"time"
)

// A Manager without a record key would silently use one nobody else knows, so
// every restart would end every session; construction refuses it.
func TestNewManagerRefusesAMissingRecordKey(t *testing.T) {
	for name, key := range map[string][]byte{"nil": nil, "empty": {}} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("NewManager without a record key did not fail")
				}
			}()
			NewManager(nil, time.Now, key)
		})
	}
}
