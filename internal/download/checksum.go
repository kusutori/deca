package download

import (
	"bufio"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ChecksumType represents the hash algorithm used for verification.
type ChecksumType string

const (
	ChecksumTypeSHA256 ChecksumType = "sha256"
	ChecksumTypeSHA512 ChecksumType = "sha512"
	ChecksumTypeMD5    ChecksumType = "md5"
	ChecksumTypeNone   ChecksumType = ""
)

// ChecksumInfo contains expected checksum verification metadata.
type ChecksumInfo struct {
	Type     ChecksumType
	Expected string
}

// VerifyChecksum streams filePath through the requested hash function and compares it
// against expected (case-insensitively).
func VerifyChecksum(filePath string, expected string, checksumType ChecksumType) error {
	var actual string
	var err error

	switch checksumType {
	case ChecksumTypeSHA256:
		actual, err = ComputeSHA256(filePath)
	case ChecksumTypeSHA512:
		actual, err = ComputeSHA512(filePath)
	default:
		return fmt.Errorf("unsupported checksum type: %s", checksumType)
	}
	if err != nil {
		return fmt.Errorf("failed to hash file: %w", err)
	}

	expected = strings.ToLower(strings.TrimSpace(expected))
	actual = strings.ToLower(actual)

	if actual != expected {
		return fmt.Errorf("checksum mismatch: expected %s, got %s", expected, actual)
	}
	return nil
}

// ParseChecksumFile parses a checksum file on disk and extracts the checksum for filename.
func ParseChecksumFile(checksumFile string, filename string) (*ChecksumInfo, error) {
	file, err := os.Open(checksumFile)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	info, err := ParseChecksumReader(file, filename)
	if err != nil {
		return nil, fmt.Errorf("checksum for %s not found in %s", filename, checksumFile)
	}
	return info, nil
}

// ParseChecksumReader parses checksum data from r for the target filename.
// Supported formats:
//   - Standard GNU/BSD: "<hash>  <filename>" or "<hash> *<filename>"
//   - BSD tag style:    "SHA256 (<filename>) = <hash>"
//   - Bare single-hash: "<hash>" (ONLY when the file contains a single bare hash line)
func ParseChecksumReader(r io.Reader, filename string) (*ChecksumInfo, error) {
	targetBase := filepath.Base(filename)
	scanner := bufio.NewScanner(r)

	var bareCandidates []*ChecksumInfo
	nonCommentLines := 0

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		nonCommentLines++

		// BSD style: SHA256 (file.tar.gz) = <hash>
		if info, ok := parseBSDChecksumLine(line, filename, targetBase); ok {
			return info, nil
		}

		parts := strings.Fields(line)
		if len(parts) >= 2 {
			hashStr := parts[0]
			if !isHexString(hashStr) {
				continue
			}
			checksumType := detectChecksumType(hashStr)
			if checksumType == ChecksumTypeNone {
				continue
			}

			fileInLine := strings.TrimPrefix(parts[len(parts)-1], "*")
			fileInLine = strings.TrimPrefix(fileInLine, "./")
			if fileInLine == filename ||
				filepath.Base(fileInLine) == targetBase ||
				strings.HasSuffix(fileInLine, "/"+targetBase) {
				return &ChecksumInfo{
					Type:     checksumType,
					Expected: strings.ToLower(hashStr),
				}, nil
			}
			continue
		}

		// Bare single-token hash line; only valid if the entire file is a single bare hash.
		if len(parts) == 1 && isHexString(parts[0]) {
			if checksumType := detectChecksumType(parts[0]); checksumType != ChecksumTypeNone && checksumType != ChecksumTypeMD5 {
				bareCandidates = append(bareCandidates, &ChecksumInfo{
					Type:     checksumType,
					Expected: strings.ToLower(parts[0]),
				})
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}

	if nonCommentLines == 1 && len(bareCandidates) == 1 {
		return bareCandidates[0], nil
	}

	return nil, fmt.Errorf("checksum for %s not found", filename)
}

func parseBSDChecksumLine(line, filename, targetBase string) (*ChecksumInfo, bool) {
	// Example: SHA256 (foo.tar.gz) = <hex>
	lparen := strings.IndexByte(line, '(')
	rparen := strings.IndexByte(line, ')')
	eq := strings.IndexByte(line, '=')
	if lparen <= 0 || rparen <= lparen || eq <= rparen {
		return nil, false
	}

	fileInLine := strings.TrimSpace(line[lparen+1 : rparen])
	hashStr := strings.TrimSpace(line[eq+1:])
	if !isHexString(hashStr) {
		return nil, false
	}
	if fileInLine != filename && filepath.Base(fileInLine) != targetBase {
		return nil, false
	}
	checksumType := detectChecksumType(hashStr)
	if checksumType == ChecksumTypeNone {
		return nil, false
	}
	return &ChecksumInfo{
		Type:     checksumType,
		Expected: strings.ToLower(hashStr),
	}, true
}

func detectChecksumType(hashStr string) ChecksumType {
	switch len(hashStr) {
	case 64:
		return ChecksumTypeSHA256
	case 128:
		return ChecksumTypeSHA512
	case 32:
		return ChecksumTypeMD5
	default:
		return ChecksumTypeNone
	}
}

// FindChecksumFile looks for a local checksum file next to assetPath (or in cwd).
func FindChecksumFile(assetPath string) string {
	dir := filepath.Dir(assetPath)
	assetName := filepath.Base(assetPath)
	baseName := strings.TrimSuffix(assetName, filepath.Ext(assetName))

	candidates := []string{
		assetName + ".sha256",
		assetName + ".sha512",
		assetName + ".sha256sum",
		assetName + ".sha512sum",
		assetName + ".checksum",
		assetName + ".md5",
		"checksums.txt",
		"checksums.txt.sha256",
		"checksums.txt.sha512",
		"checksum.txt",
		"sha256.txt",
		"sha512.txt",
		baseName + ".sha256",
		baseName + ".sha512",
	}

	for _, name := range candidates {
		full := filepath.Join(dir, name)
		if _, err := os.Stat(full); err == nil {
			return full
		}
		if dir != "." {
			if _, err := os.Stat(name); err == nil {
				return name
			}
		}
	}

	return ""
}

func isHexString(s string) bool {
	if len(s) == 0 {
		return false
	}
	for _, c := range s {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func computeFileHash(filePath string, h hash.Hash) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ComputeSHA256 computes the streaming SHA256 checksum of a file.
func ComputeSHA256(filePath string) (string, error) {
	return computeFileHash(filePath, sha256.New())
}

// ComputeSHA512 computes the streaming SHA512 checksum of a file.
func ComputeSHA512(filePath string) (string, error) {
	return computeFileHash(filePath, sha512.New())
}
