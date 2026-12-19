package sync

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"strings"
)

// 32 distinct prefixes x 64 distinct suffixes = 2048 unique, easy-to-type English-like words (11 bits/word).
// 24 words encode 264 bits = 256-bit cryptographic root seed + 8-bit SHA-256 checksum (BIP-39 structure).
var mnemonicPrefixes = [32]string{
	"al", "ar", "ba", "be", "bi", "bo", "ca", "ce",
	"co", "da", "de", "do", "el", "en", "fa", "fe",
	"ga", "go", "ha", "he", "ka", "ke", "la", "le",
	"ma", "me", "na", "no", "pa", "ra", "sa", "ta",
}

var mnemonicSuffixes = [64]string{
	"ban", "bar", "bel", "ben", "bin", "bon", "bur", "cal",
	"can", "car", "cel", "cen", "cin", "con", "cor", "dal",
	"dan", "dar", "del", "den", "din", "don", "dor", "fal",
	"fan", "far", "fel", "fen", "fin", "fon", "for", "gal",
	"gan", "gar", "gel", "gen", "gin", "gon", "hal", "han",
	"har", "hel", "hen", "kal", "kan", "kar", "kel", "ken",
	"lan", "lar", "lel", "len", "lin", "lon", "mal", "man",
	"mar", "mel", "men", "nal", "nan", "nar", "nel", "ron",
}

var (
	mnemonicWordList [2048]string
	mnemonicWordIdx  map[string]uint16
)

func init() {
	mnemonicWordIdx = make(map[string]uint16, 2048)
	idx := 0
	for _, p := range mnemonicPrefixes {
		for _, s := range mnemonicSuffixes {
			w := p + s
			mnemonicWordList[idx] = w
			mnemonicWordIdx[w] = uint16(idx)
			idx++
		}
	}
}

// GenerateRootSeed generates a cryptographically secure 256-bit (32-byte) root seed.
func GenerateRootSeed() ([]byte, error) {
	seed := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, seed); err != nil {
		return nil, fmt.Errorf("sync: generate root seed: %w", err)
	}
	return seed, nil
}

// EncodeMnemonic encodes a 32-byte root seed into a 24-word recovery phrase with an 8-bit SHA-256 checksum.
func EncodeMnemonic(seed []byte) (string, error) {
	if len(seed) != 32 {
		return "", fmt.Errorf("sync: root seed must be 32 bytes, got %d", len(seed))
	}
	sum := sha256.Sum256(seed)
	buf := make([]byte, 33)
	copy(buf[:32], seed)
	buf[32] = sum[0] // 8-bit checksum -> 264 total bits = 24 * 11 bits

	words := make([]string, 24)
	for i := 0; i < 24; i++ {
		bitPos := i * 11
		var val uint16
		for b := 0; b < 11; b++ {
			pos := bitPos + b
			byteIdx := pos / 8
			bitOff := 7 - (pos % 8)
			bit := (buf[byteIdx] >> bitOff) & 1
			val = (val << 1) | uint16(bit)
		}
		words[i] = mnemonicWordList[val]
	}
	return strings.Join(words, " "), nil
}

// DecodeMnemonic validates and decodes a 24-word recovery phrase back into its 32-byte root seed.
func DecodeMnemonic(phrase string) ([]byte, error) {
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(phrase)))
	if len(fields) != 24 {
		return nil, fmt.Errorf("sync: 恢复口令必须包含 24 个词，当前为 %d 个", len(fields))
	}
	buf := make([]byte, 33)
	for i, w := range fields {
		idx, ok := mnemonicWordIdx[w]
		if !ok {
			return nil, fmt.Errorf("sync: 恢复口令第 %d 个词 %q 无效", i+1, w)
		}
		bitPos := i * 11
		for b := 0; b < 11; b++ {
			bit := byte((idx >> (10 - b)) & 1)
			if bit == 1 {
				pos := bitPos + b
				buf[pos/8] |= 1 << (7 - (pos % 8))
			}
		}
	}
	seed := make([]byte, 32)
	copy(seed, buf[:32])
	sum := sha256.Sum256(seed)
	if buf[32] != sum[0] {
		return nil, errors.New("sync: 恢复口令校验失败，请检查拼写或词序")
	}
	return seed, nil
}
