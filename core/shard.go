package core

// FNV-1a with 64 bits, written out so that ShardOf allocates nothing.
const (
	fnvOffset64 = 14695981039346656037
	fnvPrime64  = 1099511628211
)

// ShardOf returns the run shard of a run: FNV-1a 64 over the 16 bytes of the id,
// modulo shardCount (FG29). Only the admission of a run calls it, and stores the
// result in the run's row. Everything later takes the shard from that row, so the
// number of shards can grow without moving a run. shardCount must be at least 1:
// an installation without shards is a configuration error, and ShardOf panics on it.
func ShardOf(run RunID, shardCount uint16) RunShard {
	if shardCount == 0 {
		panic("core: ShardOf needs at least one run shard")
	}
	h := uint64(fnvOffset64)
	for _, b := range run {
		h ^= uint64(b)
		h *= fnvPrime64
	}
	return RunShard(h % uint64(shardCount))
}

// Fence is carried by every write of an engine copy (FG29, FG33). A statement that
// carries it writes nothing unless the shard is held by this copy under this epoch,
// so a copy that woke up late cannot change anything.
type Fence struct {
	Shard RunShard
	Copy  CopyID
	Epoch Epoch
}
