// Package served keeps what a stream says about who serves an answer, by one rule for both request families (FG31, NR13).
package served

import "github.com/veyraco/fingers/dialect"

// Model returns the name of the served model to keep after the stream said name, where old is the name kept so far.
func Model(old string, name []byte) string { return old }

// Tier returns the service tier to keep after the stream said word, where old is the tier kept so far.
func Tier(old dialect.ServiceTier, word []byte) dialect.ServiceTier { return old }
