package backup

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	encObjectMagic   = "AXENC01\x00"
	encStreamMagic   = "AXSTR01\x00"
	encKeySize       = 32 // AES-256
	encSaltSize      = 32
	encNonceSize     = 12 // Standard GCM nonce size
	defaultPBKDF2Itr = 200_000
	defaultStreamBlk = 1 << 20 // 1 MiB framed AEAD chunks
	maxStreamBlk     = 16 << 20
)

var (
	ErrPassphraseRequired = errors.New("backup passphrase is required")
	ErrInvalidPassphrase  = errors.New("invalid backup passphrase or corrupted encrypted data")
	ErrInvalidEnvelope    = errors.New("invalid encrypted backup envelope")
)

// KDFParams stores non-secret key derivation parameters persisted in repo.json or archive headers.
type KDFParams struct {
	Algorithm  string `json:"algorithm"`  // "pbkdf2-hmac-sha256"
	Iterations int    `json:"iterations"` // e.g. 200000
	Salt       []byte `json:"salt"`       // 32 random bytes
}

// KeyMaterial holds a derived AES-256 master key and its KDF parameters.
type KeyMaterial struct {
	Key   []byte
	KDF   KDFParams
	Check []byte // HMAC-SHA256(key, "axon-backup-key-check-v1")
}

// NewKeyMaterial generates a random salt and derives a 256-bit key from passphrase.
func NewKeyMaterial(passphrase string) (*KeyMaterial, error) {
	if passphrase == "" {
		return nil, ErrPassphraseRequired
	}
	salt := make([]byte, encSaltSize)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return nil, fmt.Errorf("generate kdf salt: %w", err)
	}
	return DeriveKeyMaterial(passphrase, KDFParams{
		Algorithm:  "pbkdf2-hmac-sha256",
		Iterations: defaultPBKDF2Itr,
		Salt:       salt,
	})
}

// DeriveKeyMaterial derives a 256-bit key from passphrase using stored KDF parameters.
func DeriveKeyMaterial(passphrase string, params KDFParams) (*KeyMaterial, error) {
	if passphrase == "" {
		return nil, ErrPassphraseRequired
	}
	if params.Algorithm != "" && params.Algorithm != "pbkdf2-hmac-sha256" {
		return nil, fmt.Errorf("unsupported kdf algorithm %q", params.Algorithm)
	}
	if params.Iterations < 10_000 {
		return nil, fmt.Errorf("unsafe kdf iterations %d", params.Iterations)
	}
	if len(params.Salt) < 16 {
		return nil, fmt.Errorf("kdf salt too short (%d bytes)", len(params.Salt))
	}
	key := pbkdf2HMACSHA256([]byte(passphrase), params.Salt, params.Iterations, encKeySize)
	check := computeKeyCheck(key)
	saltCopy := append([]byte(nil), params.Salt...)
	return &KeyMaterial{
		Key: key,
		KDF: KDFParams{
			Algorithm:  "pbkdf2-hmac-sha256",
			Iterations: params.Iterations,
			Salt:       saltCopy,
		},
		Check: check,
	}, nil
}

// VerifyCheck compares the derived key check against an expected HMAC tag in constant time.
func (k *KeyMaterial) VerifyCheck(expected []byte) bool {
	if k == nil || len(expected) == 0 {
		return false
	}
	return hmac.Equal(k.Check, expected)
}

func computeKeyCheck(key []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("axon-backup-key-check-v1"))
	return mac.Sum(nil)
}

// pbkdf2HMACSHA256 implements RFC 2898 PBKDF2 with HMAC-SHA256 using only the Go standard library.
func pbkdf2HMACSHA256(password, salt []byte, iter, keyLen int) []byte {
	const hashLen = sha256.Size
	numBlocks := (keyLen + hashLen - 1) / hashLen
	out := make([]byte, 0, numBlocks*hashLen)

	var blockIdx [4]byte
	for block := 1; block <= numBlocks; block++ {
		binary.BigEndian.PutUint32(blockIdx[:], uint32(block))
		mac := hmac.New(sha256.New, password)
		mac.Write(salt)
		mac.Write(blockIdx[:])
		u := mac.Sum(nil)
		t := make([]byte, hashLen)
		copy(t, u)

		for i := 1; i < iter; i++ {
			mac.Reset()
			mac.Write(u)
			u = mac.Sum(u[:0])
			for j := range t {
				t[j] ^= u[j]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}

// SealObject encrypts a single bounded object (CAS chunk or snapshot JSON) with AES-256-GCM.
// aad binds the ciphertext to its logical object identity to prevent object-swapping attacks.
func SealObject(key, plaintext, aad []byte) ([]byte, error) {
	if len(key) != encKeySize {
		return nil, fmt.Errorf("invalid encryption key length %d", len(key))
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, encNonceSize)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("generate nonce: %w", err)
	}
	fullAAD := make([]byte, 0, len(encObjectMagic)+len(aad))
	fullAAD = append(fullAAD, encObjectMagic...)
	fullAAD = append(fullAAD, aad...)

	out := make([]byte, 0, len(encObjectMagic)+encNonceSize+len(plaintext)+gcm.Overhead())
	out = append(out, encObjectMagic...)
	out = append(out, nonce...)
	out = gcm.Seal(out, nonce, plaintext, fullAAD)
	return out, nil
}

// OpenObject decrypts an object sealed by SealObject.
func OpenObject(key, sealed, aad []byte) ([]byte, error) {
	if len(key) != encKeySize {
		return nil, fmt.Errorf("invalid encryption key length %d", len(key))
	}
	minLen := len(encObjectMagic) + encNonceSize + 16
	if len(sealed) < minLen || string(sealed[:len(encObjectMagic)]) != encObjectMagic {
		return nil, ErrInvalidEnvelope
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	nonce := sealed[len(encObjectMagic) : len(encObjectMagic)+encNonceSize]
	ct := sealed[len(encObjectMagic)+encNonceSize:]
	fullAAD := make([]byte, 0, len(encObjectMagic)+len(aad))
	fullAAD = append(fullAAD, encObjectMagic...)
	fullAAD = append(fullAAD, aad...)

	plain, err := gcm.Open(nil, nonce, ct, fullAAD)
	if err != nil {
		return nil, ErrInvalidPassphrase
	}
	return plain, nil
}

// streamHeaderSize is: 8B magic + 4B iterations + 4B blockSize + 32B salt + 12B baseNonce = 60 bytes.
const streamHeaderSize = 8 + 4 + 4 + encSaltSize + encNonceSize

// IsEncryptedStreamHeader checks whether the leading bytes start with the Axon encrypted stream magic.
func IsEncryptedStreamHeader(prefix []byte) bool {
	return len(prefix) >= len(encStreamMagic) && string(prefix[:len(encStreamMagic)]) == encStreamMagic
}

type encryptedStreamWriter struct {
	w          io.Writer
	gcm        cipher.AEAD
	header     []byte
	baseNonce  [encNonceSize]byte
	blockSize  int
	buf        []byte
	chunkIndex uint64
	closed     bool
}

// NewEncryptedStreamWriter wraps w in a chunked AEAD stream writer using constant memory.
func NewEncryptedStreamWriter(w io.Writer, passphrase string) (io.WriteCloser, error) {
	km, err := NewKeyMaterial(passphrase)
	if err != nil {
		return nil, err
	}
	return newEncryptedStreamWriterWithKM(w, km, defaultStreamBlk)
}

func newEncryptedStreamWriterWithKM(w io.Writer, km *KeyMaterial, blockSize int) (io.WriteCloser, error) {
	if blockSize <= 0 || blockSize > maxStreamBlk {
		blockSize = defaultStreamBlk
	}
	blk, err := aes.NewCipher(km.Key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	var baseNonce [encNonceSize]byte
	if _, err := io.ReadFull(rand.Reader, baseNonce[:]); err != nil {
		return nil, fmt.Errorf("generate stream nonce: %w", err)
	}
	hdr := make([]byte, streamHeaderSize)
	copy(hdr[0:8], encStreamMagic)
	binary.BigEndian.PutUint32(hdr[8:12], uint32(km.KDF.Iterations))
	binary.BigEndian.PutUint32(hdr[12:16], uint32(blockSize))
	copy(hdr[16:16+encSaltSize], km.KDF.Salt)
	copy(hdr[16+encSaltSize:streamHeaderSize], baseNonce[:])

	if _, err := w.Write(hdr); err != nil {
		return nil, fmt.Errorf("write encrypted stream header: %w", err)
	}
	return &encryptedStreamWriter{
		w:         w,
		gcm:       gcm,
		header:    hdr,
		baseNonce: baseNonce,
		blockSize: blockSize,
		buf:       make([]byte, 0, blockSize),
	}, nil
}

func (ew *encryptedStreamWriter) Write(p []byte) (int, error) {
	if ew.closed {
		return 0, errors.New("write to closed encrypted stream")
	}
	written := 0
	for len(p) > 0 {
		space := ew.blockSize - len(ew.buf)
		if space == 0 {
			if err := ew.flushChunk(false); err != nil {
				return written, err
			}
			space = ew.blockSize
		}
		n := len(p)
		if n > space {
			n = space
		}
		ew.buf = append(ew.buf, p[:n]...)
		p = p[n:]
		written += n
	}
	return written, nil
}

func (ew *encryptedStreamWriter) Close() error {
	if ew.closed {
		return nil
	}
	ew.closed = true
	return ew.flushChunk(true)
}

func (ew *encryptedStreamWriter) flushChunk(isFinal bool) error {
	nonce := deriveStreamNonce(ew.baseNonce, ew.chunkIndex)
	aad := buildStreamAAD(ew.header, ew.chunkIndex, isFinal)
	ct := ew.gcm.Seal(nil, nonce[:], ew.buf, aad)

	var frameHdr [5]byte
	if isFinal {
		frameHdr[0] = 1
	}
	binary.BigEndian.PutUint32(frameHdr[1:5], uint32(len(ct)))
	if _, err := ew.w.Write(frameHdr[:]); err != nil {
		return err
	}
	if _, err := ew.w.Write(ct); err != nil {
		return err
	}
	ew.buf = ew.buf[:0]
	ew.chunkIndex++
	return nil
}

type encryptedStreamReader struct {
	r          io.Reader
	gcm        cipher.AEAD
	header     []byte
	baseNonce  [encNonceSize]byte
	blockSize  int
	chunkIndex uint64
	buf        []byte
	eof        bool
}

// NewEncryptedStreamReader wraps r and authenticates/decrypts a stream created by NewEncryptedStreamWriter.
func NewEncryptedStreamReader(r io.Reader, passphrase string) (io.Reader, error) {
	if passphrase == "" {
		return nil, ErrPassphraseRequired
	}
	hdr := make([]byte, streamHeaderSize)
	if _, err := io.ReadFull(r, hdr); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidEnvelope, err)
	}
	if string(hdr[0:8]) != encStreamMagic {
		return nil, ErrInvalidEnvelope
	}
	iters := int(binary.BigEndian.Uint32(hdr[8:12]))
	blockSize := int(binary.BigEndian.Uint32(hdr[12:16]))
	if blockSize <= 0 || blockSize > maxStreamBlk {
		return nil, fmt.Errorf("%w: invalid block size %d", ErrInvalidEnvelope, blockSize)
	}
	salt := append([]byte(nil), hdr[16:16+encSaltSize]...)
	var baseNonce [encNonceSize]byte
	copy(baseNonce[:], hdr[16+encSaltSize:streamHeaderSize])

	km, err := DeriveKeyMaterial(passphrase, KDFParams{
		Algorithm:  "pbkdf2-hmac-sha256",
		Iterations: iters,
		Salt:       salt,
	})
	if err != nil {
		return nil, err
	}
	blk, err := aes.NewCipher(km.Key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	return &encryptedStreamReader{
		r:         r,
		gcm:       gcm,
		header:    hdr,
		baseNonce: baseNonce,
		blockSize: blockSize,
	}, nil
}

func (er *encryptedStreamReader) Read(p []byte) (int, error) {
	for len(er.buf) == 0 {
		if er.eof {
			return 0, io.EOF
		}
		var frameHdr [5]byte
		if _, err := io.ReadFull(er.r, frameHdr[:]); err != nil {
			if errors.Is(err, io.EOF) {
				// Truncated before final frame marker!
				return 0, fmt.Errorf("%w: unexpected EOF before final frame", ErrInvalidEnvelope)
			}
			return 0, err
		}
		isFinal := frameHdr[0] == 1
		if frameHdr[0] != 0 && frameHdr[0] != 1 {
			return 0, fmt.Errorf("%w: unknown frame flag %d", ErrInvalidEnvelope, frameHdr[0])
		}
		ctLen := int(binary.BigEndian.Uint32(frameHdr[1:5]))
		maxCT := er.blockSize + er.gcm.Overhead()
		if ctLen < er.gcm.Overhead() || ctLen > maxCT {
			return 0, fmt.Errorf("%w: invalid frame length %d", ErrInvalidEnvelope, ctLen)
		}
		ct := make([]byte, ctLen)
		if _, err := io.ReadFull(er.r, ct); err != nil {
			return 0, fmt.Errorf("%w: truncated frame body: %v", ErrInvalidEnvelope, err)
		}
		nonce := deriveStreamNonce(er.baseNonce, er.chunkIndex)
		aad := buildStreamAAD(er.header, er.chunkIndex, isFinal)
		plain, err := er.gcm.Open(nil, nonce[:], ct, aad)
		if err != nil {
			return 0, ErrInvalidPassphrase
		}
		er.chunkIndex++
		er.buf = plain
		if isFinal {
			er.eof = true
			// Ensure no trailing garbage bytes after the final authenticated frame.
			var extra [1]byte
			if n, err := er.r.Read(extra[:]); n > 0 || (err != nil && !errors.Is(err, io.EOF)) {
				return 0, fmt.Errorf("%w: trailing data after final frame", ErrInvalidEnvelope)
			}
			if len(er.buf) == 0 {
				return 0, io.EOF
			}
		}
	}
	n := copy(p, er.buf)
	er.buf = er.buf[n:]
	return n, nil
}

func deriveStreamNonce(base [encNonceSize]byte, index uint64) [encNonceSize]byte {
	var nonce [encNonceSize]byte
	copy(nonce[:], base[:])
	var idxBytes [8]byte
	binary.BigEndian.PutUint64(idxBytes[:], index)
	for i := 0; i < 8; i++ {
		nonce[4+i] ^= idxBytes[i]
	}
	return nonce
}

func buildStreamAAD(header []byte, index uint64, isFinal bool) []byte {
	aad := make([]byte, len(header)+9)
	copy(aad, header)
	binary.BigEndian.PutUint64(aad[len(header):len(header)+8], index)
	if isFinal {
		aad[len(header)+8] = 1
	}
	return aad
}
