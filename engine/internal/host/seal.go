package host

import (
	"bufio"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"strings"
)

// An off-site part is encrypted and then authenticated, in formats that plain openssl reads, so that a backup can be opened
// with nothing but the recovery kit:
//
//	key(label) = hex HMAC-SHA256(masterKey, "sellright-backup-<label>:<kitId>")
//	<part>.enc       openssl enc -aes-256-cbc -pbkdf2 -iter 200000 -pass pass:<key(enc)>
//	<part>.enc.hmac  hex HMAC-SHA256(key(mac), the .enc file)
//
// A set on this server is not encrypted; manifest.json.hmac, made with key(set), says which kit it belongs to.
const (
	rounds = 200_000
	magic  = "Salted__"
)

func (k kit) key(label string) string {
	m := hmac.New(sha256.New, []byte(k.MasterKey))
	m.Write([]byte("sellright-backup-" + label + ":" + k.ID))
	return hex.EncodeToString(m.Sum(nil))
}

// prove is the check code that ties a set's manifest to the kit: hex HMAC-SHA256(key(set), manifest.json).
func (k kit) prove(manifest []byte) string {
	m := hmac.New(sha256.New, []byte(k.key("set")))
	m.Write(manifest)
	return hex.EncodeToString(m.Sum(nil))
}

func (k kit) cipher(salt []byte) (cipher.Block, []byte, error) {
	derived, err := pbkdf2.Key(sha256.New, k.key("enc"), salt, rounds, 48)
	if err != nil {
		return nil, nil, err
	}
	block, err := aes.NewCipher(derived[:32])
	return block, derived[32:], err
}

// seal writes from as to and to+".hmac".
func seal(from, to string, k kit) error {
	if k.ID == "" || k.MasterKey == "" {
		return errors.New("the recovery kit's key is missing")
	}
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	salt := make([]byte, 8)
	_, _ = rand.Read(salt)
	block, iv, err := k.cipher(salt)
	if err != nil {
		return err
	}
	mac := hmac.New(sha256.New, []byte(k.key("mac")))
	w := io.MultiWriter(out, mac)
	if _, err := w.Write(append([]byte(magic), salt...)); err != nil {
		return err
	}
	mode, buffer := cipher.NewCBCEncrypter(block, iv), make([]byte, 64<<10)
	for {
		n, err := io.ReadFull(in, buffer)
		last := errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
		if err != nil && !last {
			return err
		}
		chunk := buffer[:n]
		if last {
			pad := aes.BlockSize - n%aes.BlockSize
			chunk = append(chunk, bytes.Repeat([]byte{byte(pad)}, pad)...)
		}
		mode.CryptBlocks(chunk, chunk)
		if _, err := w.Write(chunk); err != nil {
			return err
		}
		if last {
			break
		}
	}
	return errors.Join(out.Sync(), out.Close(), os.WriteFile(to+".hmac", []byte(hex.EncodeToString(mac.Sum(nil))+"\n"), 0o600))
}

// unseal proves from against from+".hmac", and only then writes its contents to to.
func unseal(from, to string, k kit) error {
	tag, err := os.ReadFile(from + ".hmac")
	if err != nil {
		return err
	}
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	mac := hmac.New(sha256.New, []byte(k.key("mac")))
	size, err := io.Copy(mac, in)
	if err != nil {
		return err
	}
	want, err := hex.DecodeString(strings.TrimSpace(string(tag)))
	if err != nil || !hmac.Equal(mac.Sum(nil), want) {
		return errors.New("the file is damaged or was changed, or this is not its recovery kit")
	}
	if _, err := in.Seek(0, io.SeekStart); err != nil {
		return err
	}
	head := make([]byte, 16)
	if _, err := io.ReadFull(in, head); err != nil || string(head[:8]) != magic || size%aes.BlockSize != 0 || size < 32 {
		return errors.New("not an encrypted backup part")
	}
	block, iv, err := k.cipher(head[8:])
	if err != nil {
		return err
	}
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	mode, buffer, left := cipher.NewCBCDecrypter(block, iv), make([]byte, 64<<10), size-16
	source := bufio.NewReader(in)
	for left > 0 {
		chunk := buffer[:min(left, int64(len(buffer)))]
		if _, err := io.ReadFull(source, chunk); err != nil {
			return err
		}
		left -= int64(len(chunk))
		mode.CryptBlocks(chunk, chunk)
		if left == 0 {
			pad := int(chunk[len(chunk)-1])
			if pad == 0 || pad > aes.BlockSize {
				return errors.New("not an encrypted backup part")
			}
			chunk = chunk[:len(chunk)-pad]
		}
		if _, err := out.Write(chunk); err != nil {
			return err
		}
	}
	return errors.Join(out.Sync(), out.Close())
}
