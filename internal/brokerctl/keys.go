package brokerctl

import (
	"errors"
	"fmt"
	"os"

	"github.com/stevegeek/lever/v2/internal/cap/ca"
	"github.com/stevegeek/lever/v2/internal/cap/token"
	"github.com/stevegeek/lever/v2/internal/state"
)

// makePrivate takes group and other access off dir. A state directory from
// an early 1.x is 0755, and the chat server refuses to put its socket in a
// directory others can reach. A link is left for that check to refuse.
func makePrivate(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() || fi.Mode().Perm()&0o077 == 0 {
		return nil
	}
	return os.Chmod(dir, fi.Mode().Perm()&0o700)
}

// EnsureKeys loads the CA and capability-signing keypair from the state dir,
// generating them (0600) on first use, so issued agent certs survive a
// broker restart.
func EnsureKeys(st state.State) (token.KeyPair, *ca.CA, error) {
	if err := os.MkdirAll(st.Dir, 0o700); err != nil {
		return token.KeyPair{}, nil, fmt.Errorf("brokerctl: state dir: %w", err)
	}
	if err := makePrivate(st.Dir); err != nil {
		return token.KeyPair{}, nil, fmt.Errorf("brokerctl: state dir: %w", err)
	}
	kp, err := loadOrGenerate(st.BrokerKey(),
		func() (token.KeyPair, error) { return token.LoadPrivate(st.BrokerKey()) },
		func() (token.KeyPair, error) {
			gen, err := token.Generate()
			if err != nil {
				return token.KeyPair{}, err
			}
			if err := gen.SavePrivate(st.BrokerKey()); err != nil {
				return token.KeyPair{}, err
			}
			return gen, gen.SavePublic(st.BrokerPub())
		})
	if err != nil {
		return token.KeyPair{}, nil, err
	}
	caInst, err := loadOrGenerate(st.CAKey(),
		func() (*ca.CA, error) { return ca.Load(st.CACert(), st.CAKey()) },
		func() (*ca.CA, error) {
			gen, err := ca.Generate()
			if err != nil {
				return nil, err
			}
			if err := gen.SaveCert(st.CACert()); err != nil {
				return nil, err
			}
			return gen, gen.SaveKey(st.CAKey())
		})
	if err != nil {
		return token.KeyPair{}, nil, err
	}
	return kp, caInst, nil
}

// loadOrGenerate expects generate to persist what it makes.
func loadOrGenerate[T any](keyPath string, load, generate func() (T, error)) (T, error) {
	if _, err := os.Stat(keyPath); errors.Is(err, os.ErrNotExist) {
		return generate()
	}
	return load()
}
