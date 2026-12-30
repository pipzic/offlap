// Package helpers carries the helper for every system a server can have, made by scripts/build.sh.
package helpers

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"sync"
)

//go:embed all:bin
var bin embed.FS

// Version names the set of helpers, so that a server gets a new one exactly when it changed.
var Version = sync.OnceValue(func() string {
	entries, _ := bin.ReadDir("bin")
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	h := sha256.New()
	for _, n := range names {
		data, _ := bin.ReadFile("bin/" + n)
		fmt.Fprintf(h, "%s %d\n", n, len(data))
		h.Write(data)
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
})

// For returns the helper for a system.
func For(os, arch string) ([]byte, error) {
	data, err := bin.ReadFile("bin/" + os + "-" + arch + ".gz")
	if err != nil {
		return nil, fmt.Errorf("this offlap has no helper for %s on %s; if you built it yourself, use scripts/build.sh", os, arch)
	}
	z, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(z)
}
