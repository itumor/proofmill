package price

import (
	"crypto/md5"
	"encoding/hex"
)

// Sign protects a bill against changes.
func Sign(key, bill string) string {
	h := md5.Sum([]byte(key + bill))
	return hex.EncodeToString(h[:])
}
