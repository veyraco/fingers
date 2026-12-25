package main

import "sync/atomic"

// proof is the rule that is broken. PROOF: it goes with the next push.
var proof atomic.Int32
