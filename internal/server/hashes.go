package server

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"time"
)

type fileHashes struct {
	MD5    string
	SHA256 string
}

// Lazy page checksums are display-only and opt-in via FILE_HASHING_ENABLED.
// When enabled, keep the read bounded so a large or slow stored object can
// never hold a file page open. Larger files show the page immediately and
// omit the checksum section.
var (
	pageHashMaxBytes int64 = 8 << 20
	pageHashTimeout        = 2 * time.Second
)

// hashReader computes display checksums only. MD5 is included because it is a
// widely used file identifier, not for authentication or integrity decisions.
func hashReader(r io.Reader) (fileHashes, error) {
	md5Hash := md5.New()
	shaHash := sha256.New()
	if _, err := io.Copy(io.MultiWriter(md5Hash, shaHash), r); err != nil {
		return fileHashes{}, fmt.Errorf("read file for checksums: %w", err)
	}
	return fileHashes{
		MD5:    hex.EncodeToString(md5Hash.Sum(nil)),
		SHA256: hex.EncodeToString(shaHash.Sum(nil)),
	}, nil
}

func (s *Server) hashObject(ctx context.Context, key string) (fileHashes, error) {
	body, err := s.objects.Open(ctx, key)
	if err != nil {
		return fileHashes{}, err
	}
	defer body.Close()
	return hashReader(body)
}
