package cable

import actioncable "github.com/basecamp/actioncable-client/go/v2"

// SubprotocolExtended is AnyCable's extended Action Cable protocol. AnyCable
// keeps a socket in its presence sets only while it speaks this one: on the
// plain protocol a computer drops out of its set once the presence TTL passes,
// connected or not, and Sabha reads it as offline.
const SubprotocolExtended = "actioncable-v1-ext-json"

// extended speaks the extended protocol in the plain protocol's frames. The
// connector asks for no stream history or session recovery, so the frames it
// gets carry nothing more it needs to read.
type extended struct{ actioncable.V1JSON }

func (extended) Subprotocol() string { return SubprotocolExtended }
