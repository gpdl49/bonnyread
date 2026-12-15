package backup

import (
	"bufio"
	"io"

	"filippo.io/age"
)

// age is distributed under BSD-3-Clause, compatible with AGPL-3.0.
func encryptArchive(target io.Writer, passphrase string) (io.WriteCloser, error) {
	if passphrase == "" {
		return archiveWriter{target}, nil
	}
	recipient, err := age.NewScryptRecipient(passphrase)
	if err != nil {
		return nil, err
	}
	recipient.SetWorkFactor(18)
	return age.Encrypt(target, recipient)
}

type archiveWriter struct{ io.Writer }

func (archiveWriter) Close() error { return nil }

func decryptArchive(source io.Reader, passphrase string) (io.Reader, bool, error) {
	buffered := bufio.NewReader(source)
	prefix, _ := buffered.Peek(len(ageHeader))
	if string(prefix) != ageHeader {
		return buffered, false, nil
	}
	if passphrase == "" {
		return nil, true, ErrEncryptedArchive
	}
	identity, err := age.NewScryptIdentity(passphrase)
	if err != nil {
		return nil, true, ErrEncryptedArchive
	}
	identity.SetMaxWorkFactor(20)
	reader, err := age.Decrypt(buffered, identity)
	if err != nil {
		return nil, true, ErrEncryptedArchive
	}
	return reader, true, nil
}
