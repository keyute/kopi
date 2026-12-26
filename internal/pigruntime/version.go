package pigruntime

import "github.com/Pi-in-Go/PiG/coding"

// Version is the PiG release linked into the binary, such as "v0.9.6".
func Version() string {
	return "v" + coding.PigVersion
}
