package thumbs

// SmallCacheVersion lets the durable queue refresh previews independently of
// the original's revision when the cache encoding changes.
func SmallCacheVersion() string { return cacheVersion }
