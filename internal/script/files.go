package script

import (
	"errors"
	"fmt"
	"io"
	"os"
	"unicode/utf8"
)

// maxFiles bounds the script and what it reads with file.
const maxFiles = 4 << 20

// files reads text files of the plugin, while the script loads: a request
// cannot choose one.
type files struct {
	root   *os.Root
	left   int64
	closed bool
}

func (f *files) read(name string) (string, error) {
	if f.closed {
		return "", errors.New("file is for the top of the script, not for handle")
	}
	// Before opening it, which would wait on a pipe.
	info, err := f.root.Stat(name)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a file", name)
	}
	file, err := f.root.Open(name)
	if err != nil {
		return "", err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, f.left+1))
	if err != nil {
		return "", err
	}
	if f.left -= int64(len(data)); f.left < 0 {
		return "", fmt.Errorf("%s: the script and its files are larger than %d MiB", name, maxFiles>>20)
	}
	if !utf8.Valid(data) {
		return "", fmt.Errorf("%s is not UTF-8 text", name)
	}
	return string(data), nil
}
