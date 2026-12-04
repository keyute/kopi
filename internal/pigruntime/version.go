package pigruntime

import "github.com/MichaelKinsy/PiG/coding"

// Version is the PiG release linked into the binary, such as "v0.9.0".
func Version() string {
	return "v" + coding.PigVersion
}
