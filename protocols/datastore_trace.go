// DataStore extensions have opaque layouts. Even short or binary fields can
// identify players, so only trace call metadata, never request or response bytes.
package protocols

import (
	"log"

	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

func tracedDataStore(next func(*Env, *prudplite.Connection, *rmc.RMCMessage) []byte) func(*Env, *prudplite.Connection, *rmc.RMCMessage) []byte {
	return func(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
		resp := next(env, c, msg)
		log.Printf("[%s] datastore-trace method=0x%X call=%d req=%dB resp=%dB", env.Name,
			msg.MethodID, msg.CallID, len(msg.Body), len(resp))
		return resp
	}
}
