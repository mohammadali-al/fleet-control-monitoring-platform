package evidenceformat

import "bytes"

// MagicSize is the number of leading bytes that identify a finalized container.
const MagicSize = 8

// IsContainer reports whether b begins with the finalized .fev container magic.
// Callers dispatch storage readers by validated magic — never by file name or
// extension — so a legacy NDJSON object renamed .fev (or the reverse) is still
// read by the reader its bytes actually require. The header parse and footer
// validation done by NewPacketReader/OpenMetadata remain the authority on
// whether the container is well formed; this only distinguishes the two codecs.
func IsContainer(b []byte) bool {
	return len(b) >= len(fileMagic) && bytes.Equal(b[:len(fileMagic)], fileMagic)
}
