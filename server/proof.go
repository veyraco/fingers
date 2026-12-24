package server

import "time"

var _ = proof

func proof() { go func() { _ = time.Now() }() }
