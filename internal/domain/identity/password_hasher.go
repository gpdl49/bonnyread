package identity

import (
	"crypto/rand"
	"sync"

	"golang.org/x/crypto/argon2"
)

// PasswordHashConfig sets the Argon2id parameters used for new hashes.
type PasswordHashConfig struct {
	MemoryKiB   uint32
	Iterations  uint32
	Parallelism uint8
}

type passwordHasher struct {
	PasswordHashConfig
	dummy func() string
}

var defaultPasswordHashConfig = PasswordHashConfig{
	MemoryKiB: ArgonMemory, Iterations: ArgonTime, Parallelism: ArgonThreads,
}
var defaultPasswordHasher = makePasswordHasher(defaultPasswordHashConfig)

func newPasswordHasher(config PasswordHashConfig) passwordHasher {
	if config.MemoryKiB == 0 {
		config.MemoryKiB = ArgonMemory
	}
	if config.Iterations == 0 {
		config.Iterations = ArgonTime
	}
	if config.Parallelism == 0 {
		config.Parallelism = ArgonThreads
	}
	if config == defaultPasswordHashConfig {
		return defaultPasswordHasher
	}
	return makePasswordHasher(config)
}

func makePasswordHasher(config PasswordHashConfig) passwordHasher {
	h := passwordHasher{PasswordHashConfig: config}
	// Unknown users still perform a password verification (IAM-059).
	h.dummy = sync.OnceValue(func() string {
		phc, err := h.newHash(rand.Text())
		if err != nil {
			panic(err)
		}
		return phc
	})
	return h
}

func (h passwordHasher) hash(password string, salt []byte) ([]byte, string) {
	key := argon2.IDKey([]byte(password), salt, h.Iterations, h.MemoryKiB, h.Parallelism, ArgonKeyLen)
	return key, EncodePHC(salt, key, h.MemoryKiB, h.Iterations, h.Parallelism)
}

func (h passwordHasher) newHash(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	_, phc := h.hash(password, salt)
	return phc, nil
}
