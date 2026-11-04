// Package newfile creates files that must not exist yet, for the files
// Wayfindr writes once and never overwrites: the default config, the client
// token, and the master key file. It is a stdlib-only leaf.
package newfile

import (
	"fmt"
	"os"
	"path/filepath"
)

// Create writes data to a new file at path with mode perm. It fails, with an
// error wrapping fs.ErrExist, if path exists, so it never overwrites. The
// parent directory must exist. On any failure after the file is created it
// removes the file, so no partial file is left behind.
//
// name is how errors refer to the file, for example the path itself or
// "key file " + path.
func Create(path string, data []byte, perm os.FileMode, name string) (err error) {
	f, err := os.OpenFile(filepath.Clean(path), os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return fmt.Errorf("create %s: %w", name, err)
	}
	defer func() {
		if cerr := f.Close(); err == nil && cerr != nil {
			err = fmt.Errorf("close %s: %w", name, cerr)
		}
		if err != nil {
			_ = os.Remove(path)
		}
	}()
	// Chmod pins the mode even under an unusual umask.
	if err := f.Chmod(perm); err != nil {
		return fmt.Errorf("chmod %s: %w", name, err)
	}
	if _, err := f.Write(data); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	return nil
}
