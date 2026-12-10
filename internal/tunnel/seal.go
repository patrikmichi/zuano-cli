package tunnel

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

// Chunk kinds bind each sealed chunk to its role, so a header cannot be
// replayed as a body chunk and a stream cannot be cut short unnoticed: only
// the last chunk is sealed as final.
const (
	kindHeader byte = 'H'
	kindData   byte = 'D'
	kindFinal  byte = 'F'
)

// Errors the exchange maps to ERROR codes.
var (
	ErrDecrypt   = errors.New("decrypt_failed")
	ErrSignature = errors.New("signature_invalid")
	ErrReplay    = errors.New("replay")
	// ErrOverloaded means the replay memory is full of requests that are still
	// fresh; the request is refused rather than an entry forgotten.
	ErrOverloaded = errors.New("the replay memory is full")
	ErrExpired    = errors.New("expired")
)

var (
	hpkeKEM  = hpke.DHKEM(ecdh.X25519())
	hpkeKDF  = hpke.HKDFSHA256()
	hpkeAEAD = hpke.AES256GCM()
)

// KeyID names a signing key: the first 8 bytes of its SHA-256, in hex.
func KeyID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:8])
}

// AgentKey is one identity key pair of the agent: Ed25519 for signatures and
// X25519 for the keys requests are sealed to.
type AgentKey struct {
	SignPriv  ed25519.PrivateKey `json:"-"`
	EncPriv   []byte             `json:"-"`
	CreatedAt time.Time          `json:"created_at"`
	NotAfter  time.Time          `json:"not_after"`
	// RetiredAt is set when a rotation replaced the key; it still opens
	// requests sealed to it until the gateway stops sealing to it.
	RetiredAt *time.Time `json:"retired_at,omitempty"`
}

// GenerateKey makes a fresh key pair valid for the given time.
func GenerateKey(now time.Time, valid time.Duration) (AgentKey, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return AgentKey{}, err
	}
	enc, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return AgentKey{}, err
	}
	return AgentKey{SignPriv: priv, EncPriv: enc.Bytes(), CreatedAt: now, NotAfter: now.Add(valid)}, nil
}

// SignPub is the public signing key.
func (k AgentKey) SignPub() ed25519.PublicKey { return k.SignPriv.Public().(ed25519.PublicKey) }

// KID is the key's id.
func (k AgentKey) KID() string { return KeyID(k.SignPub()) }

// EncPub is the public encryption key.
func (k AgentKey) EncPub() []byte {
	priv, err := ecdh.X25519().NewPrivateKey(k.EncPriv)
	if err != nil {
		return nil
	}
	return priv.PublicKey().Bytes()
}

// GatewayKeys are the gateway's request-signing keys by kid.
type GatewayKeys map[string]ed25519.PublicKey

// ParseJWKS reads a JWK set of Ed25519 keys.
func ParseJWKS(data []byte) (GatewayKeys, error) {
	var doc struct {
		Keys []struct {
			Kty string `json:"kty"`
			Crv string `json:"crv"`
			Kid string `json:"kid"`
			X   string `json:"x"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("the gateway key set is not JSON: %w", err)
	}
	out := GatewayKeys{}
	for _, k := range doc.Keys {
		if k.Kty != "OKP" || k.Crv != "Ed25519" || k.Kid == "" {
			continue
		}
		x, err := base64.RawURLEncoding.DecodeString(k.X)
		if err != nil || len(x) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("gateway key %q is not an Ed25519 key", k.Kid)
		}
		out[k.Kid] = ed25519.PublicKey(x)
	}
	if len(out) == 0 {
		return nil, errors.New("the gateway key set has no Ed25519 key")
	}
	return out, nil
}

// Routing is the part of a request the broker may read.
type Routing struct {
	RequestID  string `json:"request_id"`
	Target     string `json:"target"`
	Kind       string `json:"kind"`
	DeadlineMs int64  `json:"deadline_ms"`
}

// WrappedKey is the content key sealed to one agent key with HPKE.
type WrappedKey struct {
	KID string `json:"kid"`
	Enc []byte `json:"enc"`
	CT  []byte `json:"ct"`
}

// OpenEnvelope is the payload of an OPEN frame.
type OpenEnvelope struct {
	Routing      json.RawMessage `json:"routing"`
	Keys         json.RawMessage `json:"keys"`
	GatewayKID   string          `json:"gateway_kid"`
	SealedHeader []byte          `json:"sealed_header"`
	HeaderSig    []byte          `json:"header_sig"`
}

// FileRef names a file the agent fetches itself.
type FileRef struct {
	Param  string `json:"param"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Spill is where the agent may stream a large response instead of sending it
// through the tunnel.
type Spill struct {
	UploadURL string `json:"upload_url"`
	FileID    string `json:"file_id"`
	MaxBytes  int64  `json:"max_bytes"`
	ExpiresAt int64  `json:"expires_at_ms"`
}

// RequestHeader is the sealed header of a request.
type RequestHeader struct {
	V                int                 `json:"v"`
	RequestID        string              `json:"request_id"`
	OrgID            string              `json:"org_id"`
	NetworkID        string              `json:"network_id"`
	Target           string              `json:"target"`
	Kind             string              `json:"kind"`
	Method           string              `json:"method"`
	Path             string              `json:"path"`
	Query            string              `json:"query,omitempty"`
	Headers          map[string][]string `json:"headers,omitempty"`
	CredentialsMode  string              `json:"credentials_mode"`
	MaxResponseBytes int64               `json:"max_response_bytes"`
	DeadlineUnixMs   int64               `json:"deadline_unix_ms"`
	IssuedAtMs       int64               `json:"issued_at_ms"`
	Nonce            []byte              `json:"nonce"`
	IdempotencyKey   string              `json:"idempotency_key,omitempty"`
	TraceID          string              `json:"trace_id,omitempty"`
	AuditRef         string              `json:"audit_ref,omitempty"`
	RespPub          []byte              `json:"resp_pub"`
	BodySHA256       string              `json:"body_sha256,omitempty"`
	FileRefs         []FileRef           `json:"file_refs,omitempty"`
	Spill            *Spill              `json:"spill,omitempty"`
}

// RequestTrailer is the sealed last chunk of a request stream.
type RequestTrailer struct {
	Sig []byte `json:"sig"`
}

// ResponseHeader is the sealed first chunk of a response.
type ResponseHeader struct {
	RequestID string              `json:"request_id"`
	Status    int                 `json:"status"`
	Headers   map[string][]string `json:"headers,omitempty"`
	Spilled   *SpilledFile        `json:"spilled,omitempty"`
}

// SpilledFile says a large response was streamed to the file store.
type SpilledFile struct {
	FileID      string `json:"file_id"`
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256"`
	ContentType string `json:"content_type,omitempty"`
}

// ResponseTrailer is the sealed last chunk of a response stream.
type ResponseTrailer struct {
	AgentKID   string `json:"agent_kid"`
	Sig        []byte `json:"sig"`
	UpstreamMs int64  `json:"upstream_ms"`
	AgentMs    int64  `json:"agent_ms"`
	Bytes      int64  `json:"bytes"`
}

// streamCipher is the STREAM construction over AES-256-GCM: the nonce is a
// 4-byte prefix and an 8-byte chunk counter, and the chunk kind is the
// associated data.
type streamCipher struct {
	aead   cipher.AEAD
	prefix [4]byte
	ctr    uint64
	roll   [32]byte
}

func newStreamCipher(cek []byte, label string) (*streamCipher, error) {
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	s := &streamCipher{aead: aead, roll: sha256.Sum256([]byte("ctun.v1 stream"))}
	sum := sha256.Sum256(append(append([]byte(nil), cek...), label...))
	copy(s.prefix[:], sum[:4])
	return s, nil
}

func (s *streamCipher) nonce() []byte {
	n := make([]byte, 12)
	copy(n, s.prefix[:])
	binary.BigEndian.PutUint64(n[4:], s.ctr)
	return n
}

func (s *streamCipher) seal(kind byte, pt []byte) []byte {
	ct := s.aead.Seal(nil, s.nonce(), pt, []byte{kind})
	s.advance(kind, ct)
	return ct
}

func (s *streamCipher) open(kind byte, ct []byte) ([]byte, error) {
	pt, err := s.aead.Open(nil, s.nonce(), ct, []byte{kind})
	if err != nil {
		return nil, ErrDecrypt
	}
	s.advance(kind, ct)
	return pt, nil
}

func (s *streamCipher) advance(kind byte, ct []byte) {
	s.ctr++
	if kind == kindData {
		h := sha256.New()
		h.Write(s.roll[:])
		h.Write(ct)
		h.Sum(s.roll[:0])
	}
}

// requestDigest binds the routing header, the wrapped keys and the sealed
// header together, each with its length.
func requestDigest(routing, keys, sealed []byte) [32]byte {
	h := sha256.New()
	for _, part := range [][]byte{routing, keys, sealed} {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(part)))
		h.Write(n[:])
		h.Write(part)
	}
	var out [32]byte
	h.Sum(out[:0])
	return out
}

func headerSigMessage(d [32]byte) []byte { return digestOf("ctun.v1 header", d[:]) }

func endSigMessage(d [32]byte, roll [32]byte) []byte { return digestOf("ctun.v1 end", d[:], roll[:]) }

func digestOf(label string, parts ...[]byte) []byte {
	h := sha256.New()
	h.Write([]byte(label))
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

func hpkeInfo(label, requestID string) []byte { return []byte("ctun.v1 " + label + " " + requestID) }

// Request is an OPEN frame that was unwrapped and checked.
type Request struct {
	Header     RequestHeader
	Routing    Routing
	GatewayKID string
	digest     [32]byte
	stream     *streamCipher
	gateway    ed25519.PublicKey
	// mu guards ended: the stream is read in order by one reader, but its state must not depend on that.
	mu    sync.Mutex
	ended bool
}

// ErrStreamEnded means a chunk was offered after the stream ended, by the final
// chunk or by a chunk that did not open.
var ErrStreamEnded = fmt.Errorf("%w: the request stream has ended", ErrDecrypt)

// OpenRequest unwraps the content key with one of the agent's keys, checks the
// gateway's signature over the header and opens the header. It does not check
// freshness or replay; see Guard.
func OpenRequest(env OpenEnvelope, keys []AgentKey, gw GatewayKeys) (*Request, error) {
	var routing Routing
	if err := json.Unmarshal(env.Routing, &routing); err != nil {
		return nil, fmt.Errorf("%w: routing header", ErrDecrypt)
	}
	var wrapped []WrappedKey
	if err := json.Unmarshal(env.Keys, &wrapped); err != nil {
		return nil, fmt.Errorf("%w: wrapped keys", ErrDecrypt)
	}
	pub, ok := gw[env.GatewayKID]
	if !ok {
		return nil, fmt.Errorf("%w: unknown gateway key %q", ErrSignature, env.GatewayKID)
	}
	d := requestDigest(env.Routing, env.Keys, env.SealedHeader)
	if !ed25519.Verify(pub, headerSigMessage(d), env.HeaderSig) {
		return nil, ErrSignature
	}
	var cek []byte
	for _, k := range keys {
		for _, w := range wrapped {
			if w.KID != k.KID() {
				continue
			}
			priv, err := hpkeKEM.NewPrivateKey(k.EncPriv)
			if err != nil {
				continue
			}
			rcpt, err := hpke.NewRecipient(w.Enc, priv, hpkeKDF, hpkeAEAD, hpkeInfo("request key", routing.RequestID))
			if err != nil {
				continue
			}
			if cek, err = rcpt.Open(nil, w.CT); err == nil {
				break
			}
			cek = nil
		}
		if cek != nil {
			break
		}
	}
	if cek == nil {
		return nil, fmt.Errorf("%w: no key of this agent opens the request", ErrDecrypt)
	}
	stream, err := newStreamCipher(cek, "request")
	if err != nil {
		return nil, ErrDecrypt
	}
	raw, err := stream.open(kindHeader, env.SealedHeader)
	if err != nil {
		return nil, err
	}
	var h RequestHeader
	if err := json.Unmarshal(raw, &h); err != nil {
		return nil, fmt.Errorf("%w: request header", ErrDecrypt)
	}
	if h.RequestID != routing.RequestID || h.Target != routing.Target || h.Kind != routing.Kind {
		return nil, fmt.Errorf("%w: the routing header does not match the sealed one", ErrSignature)
	}
	return &Request{Header: h, Routing: routing, GatewayKID: env.GatewayKID, digest: d, stream: stream, gateway: pub}, nil
}

// Chunk opens the next body chunk. What it returns has not been checked against
// the gateway's signature over the whole stream: that happens in Final, so the
// body must not be acted on before Final returns nil. A chunk that does not
// open ends the stream, and so does Final.
func (r *Request) Chunk(ct []byte) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended {
		return nil, ErrStreamEnded
	}
	pt, err := r.stream.open(kindData, ct)
	if err != nil {
		r.ended = true
	}
	return pt, err
}

// Final opens the last chunk and checks the gateway's signature over the whole
// stream, so a body that was cut, reordered or altered is refused. It can be
// called once; afterwards the stream accepts nothing.
func (r *Request) Final(ct []byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended {
		return ErrStreamEnded
	}
	r.ended = true
	raw, err := r.stream.open(kindFinal, ct)
	if err != nil {
		return err
	}
	var t RequestTrailer
	if err := json.Unmarshal(raw, &t); err != nil {
		return ErrDecrypt
	}
	if !ed25519.Verify(r.gateway, endSigMessage(r.digest, r.stream.roll), t.Sig) {
		return ErrSignature
	}
	return nil
}

// ResponseSealer seals a response to the gateway's ephemeral key and signs it
// with the agent's identity key.
type ResponseSealer struct {
	stream    *streamCipher
	enc       []byte
	requestID string
	key       AgentKey
	headerCT  []byte
}

// NewResponseSealer derives the response key with HPKE to resp_pub.
func NewResponseSealer(respPub []byte, requestID string, key AgentKey) (*ResponseSealer, error) {
	pub, err := hpkeKEM.NewPublicKey(respPub)
	if err != nil {
		return nil, fmt.Errorf("%w: response key", ErrDecrypt)
	}
	enc, sender, err := hpke.NewSender(pub, hpkeKDF, hpkeAEAD, hpkeInfo("response", requestID))
	if err != nil {
		return nil, err
	}
	cek, err := sender.Export("ctun.v1 response key", 32)
	if err != nil {
		return nil, err
	}
	stream, err := newStreamCipher(cek, "response")
	if err != nil {
		return nil, err
	}
	return &ResponseSealer{stream: stream, enc: enc, requestID: requestID, key: key}, nil
}

// Header returns the payload of the DATA frame that opens the response.
func (r *ResponseSealer) Header(h ResponseHeader) ([]byte, error) {
	h.RequestID = r.requestID
	raw, err := json.Marshal(h)
	if err != nil {
		return nil, err
	}
	r.headerCT = r.stream.seal(kindHeader, raw)
	return append(append([]byte(nil), r.enc...), r.headerCT...), nil
}

// Chunk seals one body chunk.
func (r *ResponseSealer) Chunk(p []byte) []byte { return r.stream.seal(kindData, p) }

func responseSigMessage(requestID string, enc, headerCT []byte, roll [32]byte) []byte {
	return digestOf("ctun.v1 response", []byte(requestID), enc, headerCT, roll[:])
}

// End seals the trailer with the agent's signature over the response.
func (r *ResponseSealer) End(t ResponseTrailer) ([]byte, error) {
	t.AgentKID = r.key.KID()
	t.Sig = ed25519.Sign(r.key.SignPriv, responseSigMessage(r.requestID, r.enc, r.headerCT, r.stream.roll))
	raw, err := json.Marshal(t)
	if err != nil {
		return nil, err
	}
	return r.stream.seal(kindFinal, raw), nil
}

// restartSkew is how far before its start the agent still accepts a request:
// the clock the broker reported is only as exact as one round trip.
const restartSkew = 5 * time.Second

// maxRemembered bounds the replay memory (two entries per request).
const maxRemembered = 1 << 20

// maxClockSkew is the most the agent lets the broker move its clock. The broker
// is not trusted, so a clock it reports beyond this is refused, and with the
// agent's own clock as the reference an old request cannot be made to look new.
const maxClockSkew = 30 * time.Second

// ClockSkewError reports a broker clock too far from the agent's own.
type ClockSkewError struct{ Offset time.Duration }

func (e *ClockSkewError) Error() string {
	dir := "ahead of"
	if e.Offset < 0 {
		dir = "behind"
	}
	return fmt.Sprintf("the broker's clock is %s %s this machine's, more than the %s the agent allows: set this machine's clock (NTP); the agent does not take the broker's word for the time", e.Offset.Abs().Round(time.Second), dir, maxClockSkew)
}

// maxMarkAhead bounds how far a stored mark may lie ahead of the clock.
const maxMarkAhead = 366 * 24 * time.Hour

// ceilingLead is how far past the newest accepted request the persisted mark is
// written, so that a write is needed every few seconds and not for every
// request, and what was accepted is still covered if the process dies between
// writes.
const ceilingLead = 3 * time.Second

// Guard refuses requests that are stale, repeated or meant for someone else.
// It remembers nonces and request ids for Memory (never less than the freshness
// window plus the largest clock skew), so a request seen in this process is not
// run twice. A restart loses that memory; two things close the gap: SetStart
// refuses what was issued before the process started, and LoadHighWater keeps,
// in a file, a time at or beyond the newest request ever accepted, which the
// next process refuses to go back past, whatever its clock says. Safe for
// concurrent use.
type Guard struct {
	OrgID, NetworkID string
	Window           time.Duration
	Memory           time.Duration
	mu               sync.Mutex
	// offset is the gateway's clock minus the agent's, from HELLO_ACK, at most maxClockSkew.
	offset  time.Duration
	started time.Time
	seen    map[string]time.Time
	// maxIssued is the newest issue time accepted by this process. Requests
	// reorder freely inside the freshness window, so it only refuses what is a
	// whole window older: the memory of such a request may have been dropped
	// while the clock jumped, and a clock put back would make it fresh again.
	maxIssued time.Time
	// floor is the persisted mark of earlier processes: nothing issued at or
	// before it is accepted. ceiling is the mark in the file now.
	floor, ceiling time.Time
	statePath      string
	// writeErr is set once a write failed, so the failure is reported once.
	writeErr error
}

// NewGuard starts a guard for one identity.
func NewGuard(orgID, networkID string) *Guard {
	return &Guard{OrgID: orgID, NetworkID: networkID, Window: 60 * time.Second, Memory: 5 * time.Minute, seen: map[string]time.Time{}}
}

// SetOffset sets the gateway's clock minus the agent's. An offset beyond
// maxClockSkew is refused and the previous one kept.
func (g *Guard) SetOffset(d time.Duration) error {
	if d.Abs() > maxClockSkew {
		return &ClockSkewError{Offset: d}
	}
	g.mu.Lock()
	g.offset = d
	g.mu.Unlock()
	return nil
}

// SetStart records when this process started, on the agent's clock. A request
// issued before then, beyond restartSkew, is refused even inside the freshness
// window, because a copy of it could have been seen before the replay memory
// was lost. Without a start there is no such floor.
func (g *Guard) SetStart(t time.Time) {
	g.mu.Lock()
	g.started = t
	g.mu.Unlock()
}

type highWaterFile struct {
	V           int   `json:"v"`
	HighWaterMs int64 `json:"high_water_ms"`
}

// LoadHighWater reads the mark an earlier process left in path and keeps
// writing it there. A missing file is a first start. A file that cannot be read,
// is not ours or holds a time beyond anything this machine could have seen is
// reported and ignored: the guard then relies on SetStart alone, as with no
// file, and writes a fresh one.
func (g *Guard) LoadHighWater(path string, now time.Time) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.statePath = path
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("the replay state %s cannot be read: %w", path, err)
	}
	var f highWaterFile
	if err := json.Unmarshal(raw, &f); err != nil || f.V != 1 || f.HighWaterMs <= 0 {
		return fmt.Errorf("the replay state %s is not valid and is ignored", path)
	}
	mark := time.UnixMilli(f.HighWaterMs)
	// A mark ahead of the clock is what a clock put back looks like, and
	// refusing everything until the clock catches up is the point; only one
	// beyond any clock setting someone would make is taken for damage.
	if mark.After(now.Add(maxMarkAhead)) {
		return fmt.Errorf("the replay state %s is more than a year ahead of this machine's clock and is ignored", path)
	}
	g.floor, g.ceiling = mark, mark
	return nil
}

// persistLocked moves the file's mark ahead of issued when it is about to fall
// behind it.
func (g *Guard) persistLocked(issued time.Time) {
	if g.statePath == "" || issued.Add(time.Second).Before(g.ceiling) {
		return
	}
	mark := issued.Add(ceilingLead)
	raw, _ := json.Marshal(highWaterFile{V: 1, HighWaterMs: mark.UnixMilli()})
	if err := writeFileAtomic(g.statePath, raw); err != nil {
		g.writeErr = err
		return
	}
	g.ceiling = mark
}

// WriteError returns the first error from saving the mark, if any.
func (g *Guard) WriteError() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.writeErr
}

func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".replay-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Check validates freshness, identity and uniqueness of a request header.
func (g *Guard) Check(h RequestHeader, now time.Time) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if h.V != ProtoVersion {
		return fmt.Errorf("%w: header version %d", ErrDecrypt, h.V)
	}
	if h.OrgID != g.OrgID || h.NetworkID != g.NetworkID {
		return fmt.Errorf("%w: the request is for another organisation or network", ErrSignature)
	}
	issued := time.UnixMilli(h.IssuedAtMs)
	if d := now.Add(g.offset).Sub(issued); d > g.Window || d < -g.Window {
		return ErrExpired
	}
	if !g.started.IsZero() && issued.Before(g.started.Add(g.offset).Add(-restartSkew)) {
		return fmt.Errorf("%w: issued before this agent started", ErrExpired)
	}
	if !g.floor.IsZero() && !issued.After(g.floor) {
		return fmt.Errorf("%w: issued before this agent last stopped", ErrExpired)
	}
	if issued.Before(g.maxIssued.Add(-g.Window)) {
		return fmt.Errorf("%w: more than a window older than a request this agent already accepted", ErrExpired)
	}
	if len(h.Nonce) != 16 {
		return fmt.Errorf("%w: nonce", ErrDecrypt)
	}
	// A request stays acceptable for 2*Window on the clock it is judged by,
	// which itself may move by up to maxClockSkew either way; the memory must
	// outlast that, or a request could be accepted again after it was
	// forgotten. Requests may arrive in any order inside the window: it is the
	// nonce and the request id that make each one run once.
	memory := max(g.Memory, 2*g.Window+2*maxClockSkew+restartSkew)
	for k, t := range g.seen {
		if now.Sub(t) > memory {
			delete(g.seen, k)
		}
	}
	nk, rk := "n:"+hex.EncodeToString(h.Nonce), "r:"+h.RequestID
	if _, dup := g.seen[nk]; dup {
		return ErrReplay
	}
	if _, dup := g.seen[rk]; dup {
		return ErrReplay
	}
	if len(g.seen) >= maxRemembered {
		// Forgetting an entry early would reopen replay; refusing is safe.
		return ErrOverloaded
	}
	g.seen[nk], g.seen[rk] = now, now
	if issued.After(g.maxIssued) {
		g.maxIssued = issued
	}
	g.persistLocked(issued)
	return nil
}
