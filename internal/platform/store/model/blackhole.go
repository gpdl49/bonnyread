package model

import (
	"crypto/sha256"
	"time"
)

type BlackholeFileID struct{ Device, Inode uint64 }

type RootIDs struct{ Watch, Completed BlackholeFileID }

type Baseline struct {
	Tree        [sha256.Size]byte
	Since, Last time.Time
}
