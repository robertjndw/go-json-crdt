package crdt

// PatchCodec turns patches into bytes and back. Storage and transport can depend
// on this interface instead of a particular format.
//
// Only SpecBinaryPatchCodec represents every constant. In the JSON formats, inside
// of objects and arrays, binary data turns into a Base64 string and Undefined into
// an empty object. NaN and infinite numbers cannot be encoded at all. A float64
// beyond 2^53 without a fraction can come back as an integer with the same JSON
// text. All of this applies to the codecs for models as well.
type PatchCodec interface {
	Encode(p *Patch) ([]byte, error)
	Decode(data []byte) (*Patch, error)
}

// ModelCodec turns models, with all of their CRDT state, into bytes and back. The
// decoded model belongs to the given session, see DecodeModelVerbose.
//
// Decoding untrusted data is safe, but viewing the result may not be: nodes can be
// shared, so the view of a small model can be exponentially large. Package sync
// refuses such models; otherwise, call observe.PathIndex.Check first.
type ModelCodec interface {
	Encode(m *Model) ([]byte, error)
	Decode(data []byte, sessionID uint64) (*Model, error)
}

// Codecs for patches. See PatchCodec for the limits of the JSON formats.
type (
	// SpecBinaryPatchCodec is the binary format of the specification: the smallest
	// and fastest one. See codec_binary.go for details.
	SpecBinaryPatchCodec struct{}
	// CompactJSONPatchCodec is MarshalPatchCompact.
	CompactJSONPatchCodec struct{}
	// VerboseJSONPatchCodec is MarshalPatchVerbose.
	VerboseJSONPatchCodec struct{}
	// ZlibCompactPatchCodec is EncodePatchBinary: compressed compact JSON. It is
	// not part of the specification.
	ZlibCompactPatchCodec struct{}
)

// Codecs for models.
type (
	// SpecBinaryModelCodec is the binary structural format of the specification.
	// See model_codec_binary.go for details.
	SpecBinaryModelCodec struct{}
	// SpecCompactModelCodec is MarshalModelCompact.
	SpecCompactModelCodec struct{}
	// VerboseJSONModelCodec is MarshalModelVerbose.
	VerboseJSONModelCodec struct{}
)

func (CompactJSONPatchCodec) Encode(p *Patch) ([]byte, error)    { return MarshalPatchCompact(p) }
func (CompactJSONPatchCodec) Decode(data []byte) (*Patch, error) { return UnmarshalPatchCompact(data) }

func (VerboseJSONPatchCodec) Encode(p *Patch) ([]byte, error)    { return MarshalPatchVerbose(p) }
func (VerboseJSONPatchCodec) Decode(data []byte) (*Patch, error) { return UnmarshalPatchVerbose(data) }

func (ZlibCompactPatchCodec) Encode(p *Patch) ([]byte, error)    { return EncodePatchBinary(p) }
func (ZlibCompactPatchCodec) Decode(data []byte) (*Patch, error) { return DecodePatchBinary(data) }

func (SpecCompactModelCodec) Encode(m *Model) ([]byte, error) { return MarshalModelCompact(m) }
func (SpecCompactModelCodec) Decode(data []byte, sessionID uint64) (*Model, error) {
	return UnmarshalModelCompact(data, sessionID)
}

func (VerboseJSONModelCodec) Encode(m *Model) ([]byte, error) { return MarshalModelVerbose(m) }
func (VerboseJSONModelCodec) Decode(data []byte, sessionID uint64) (*Model, error) {
	return UnmarshalModelVerbose(data, sessionID)
}
