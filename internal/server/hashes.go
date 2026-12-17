package server

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
)

type fileHashes struct {
	MD5    string
	SHA256 string
}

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
