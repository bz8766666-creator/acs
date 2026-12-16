package secretbox

import (
	"bufio"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
)

const (
	backupMagic     = "ARTEXBK1"
	backupChunkSize = 64 * 1024
	backupNonceSize = 8 // 8-byte random prefix + 4-byte chunk counter
)

// backupEncryptWriter encrypts a backup stream in independently authenticated
// chunks. The header carries a random 8-byte nonce prefix; each chunk has a
// 4-byte plaintext length followed by the AES-GCM ciphertext+tag.
type backupEncryptWriter struct {
	w           io.Writer
	aead        cipher.AEAD
	noncePrefix [backupNonceSize]byte
	counter     uint32
	buf         []byte
	closed      bool
}

// NewBackupEncryptWriter returns a writer that encrypts all bytes written to it.
func NewBackupEncryptWriter(w io.Writer) (io.WriteCloser, error) {
	k := currentKey()
	if len(k) != 32 {
		return nil, errors.New("secret key is not loaded")
	}
	aead, err := newAEAD(k)
	if err != nil {
		return nil, err
	}
	ew := &backupEncryptWriter{w: w, aead: aead, buf: make([]byte, 0, backupChunkSize)}
	if _, err := rand.Read(ew.noncePrefix[:]); err != nil {
		return nil, err
	}
	if _, err := io.WriteString(w, backupMagic); err != nil {
		return nil, err
	}
	if _, err := w.Write(ew.noncePrefix[:]); err != nil {
		return nil, err
	}
	return ew, nil
}

func (e *backupEncryptWriter) Write(p []byte) (int, error) {
	if e.closed {
		return 0, errors.New("backup encrypt writer is closed")
	}
	total := len(p)
	for len(p) > 0 {
		space := backupChunkSize - len(e.buf)
		n := min(space, len(p))
		e.buf = append(e.buf, p[:n]...)
		p = p[n:]
		if len(e.buf) == backupChunkSize {
			if err := e.flushChunk(); err != nil {
				return total - len(p), err
			}
		}
	}
	return total, nil
}

func (e *backupEncryptWriter) chunkNonce(counter uint32) []byte {
	nonce := make([]byte, e.aead.NonceSize())
	copy(nonce, e.noncePrefix[:])
	binary.BigEndian.PutUint32(nonce[backupNonceSize:], counter)
	return nonce
}

func (e *backupEncryptWriter) writeChunk(plain []byte) error {
	sealed := e.aead.Seal(nil, e.chunkNonce(e.counter), plain, nil)
	e.counter++
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(plain)))
	if _, err := e.w.Write(length[:]); err != nil {
		return err
	}
	_, err := e.w.Write(sealed)
	return err
}

func (e *backupEncryptWriter) flushChunk() error {
	if len(e.buf) == 0 {
		return nil
	}
	err := e.writeChunk(e.buf)
	e.buf = e.buf[:0]
	return err
}

// Close flushes the final data chunk and writes an authenticated empty EOF chunk.
func (e *backupEncryptWriter) Close() error {
	if e.closed {
		return nil
	}
	if err := e.flushChunk(); err != nil {
		return err
	}
	e.closed = true
	return e.writeChunk(nil)
}

type backupDecryptReader struct {
	r           *bufio.Reader
	aead        cipher.AEAD
	noncePrefix [backupNonceSize]byte
	counter     uint32
	buf         []byte
	eof         bool
}

// OpenBackupStream detects an encrypted backup and returns a reader yielding the
// original plaintext. Legacy unencrypted backups are returned unchanged (wrapped
// in a buffered reader). An encrypted backup without a loaded key is an error.
func OpenBackupStream(r io.Reader) (io.Reader, error) {
	br := bufio.NewReaderSize(r, backupChunkSize+64)
	peek, err := br.Peek(len(backupMagic))
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if string(peek) != backupMagic {
		return br, nil
	}
	k := currentKey()
	if len(k) != 32 {
		return nil, errors.New("backup is encrypted but the secret key is not loaded")
	}
	aead, err := newAEAD(k)
	if err != nil {
		return nil, err
	}
	if _, err := br.Discard(len(backupMagic)); err != nil {
		return nil, err
	}
	dr := &backupDecryptReader{r: br, aead: aead}
	if _, err := io.ReadFull(br, dr.noncePrefix[:]); err != nil {
		return nil, errors.New("encrypted backup header is truncated")
	}
	return dr, nil
}

func (d *backupDecryptReader) chunkNonce(counter uint32) []byte {
	nonce := make([]byte, d.aead.NonceSize())
	copy(nonce, d.noncePrefix[:])
	binary.BigEndian.PutUint32(nonce[backupNonceSize:], counter)
	return nonce
}

func (d *backupDecryptReader) readChunk() error {
	var length [4]byte
	if _, err := io.ReadFull(d.r, length[:]); err != nil {
		return err
	}
	n := binary.BigEndian.Uint32(length[:])
	if n > backupChunkSize {
		return errors.New("encrypted backup chunk is too large")
	}
	ciphertext := make([]byte, n+uint32(d.aead.Overhead()))
	if _, err := io.ReadFull(d.r, ciphertext); err != nil {
		return err
	}
	plain, err := d.aead.Open(nil, d.chunkNonce(d.counter), ciphertext, nil)
	if err != nil {
		return errors.New("encrypted backup authentication failed")
	}
	d.counter++
	if n == 0 {
		d.eof = true
		return nil
	}
	d.buf = plain
	return nil
}

func (d *backupDecryptReader) Read(p []byte) (int, error) {
	for len(d.buf) == 0 {
		if d.eof {
			return 0, io.EOF
		}
		if err := d.readChunk(); err != nil {
			return 0, err
		}
	}
	n := copy(p, d.buf)
	d.buf = d.buf[n:]
	return n, nil
}
