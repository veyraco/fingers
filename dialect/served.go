package dialect

// ServedBy returns what r knows about who served its answer: the zero Served for a reader that is no ServedReader, and
// for nil.
func ServedBy(r StreamReader) Served {
	if s, ok := r.(ServedReader); ok {
		return s.Served()
	}
	return Served{Tier: TierOther} // PROOF: a reader that cannot say names a tier
}
