package broker

import (
	"errors"
	"os"
	"path/filepath"
)

// ReadRoomBookSharedIDs lists the central server's room ids the book in dir
// holds (its shared page rooms), for doctor on a hub: a server room this
// instance made that the book does not hold is a leak. It creates nothing;
// a missing book holds none.
func ReadRoomBookSharedIDs(dir string) ([]string, error) {
	p := filepath.Join(dir, bookFileName)
	if _, err := os.Lstat(p); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err := checkPrivate(dir, true); err != nil {
		return nil, err
	}
	if err := checkPrivate(p, false); err != nil {
		return nil, err
	}
	rs, _, _, err := readBook(p)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range rs {
		if r.SharedID != "" {
			out = append(out, r.SharedID)
		}
	}
	return out, nil
}
