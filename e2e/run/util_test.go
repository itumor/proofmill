package run

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
)

var (
	built    sync.Once
	buildErr string
	folders  sync.Map // sandbox to its data folder
)

func random() string { b := make([]byte, 5); rand.Read(b); return hex.EncodeToString(b) }

func folder(s any) string { d, _ := folders.Load(s); return d.(string) }
