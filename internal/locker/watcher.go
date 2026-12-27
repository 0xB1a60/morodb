package locker

// SetWatcher sets the lowest version the watcher of the instance still needs. Only a new watcher is written to the
// locker right away. Later versions are written by the next heartbeat: until then the locker has a lower version,
// which only holds the compaction back a bit longer
func (c *Client) SetWatcher(version uint64) {
	previous := c.currentWatcherVersion.Swap(version)
	c.needsCleanup.Store(true)

	if previous == 0 {
		c.requestRefresh()
	}
}

func (c *Client) RemoveWatcher() {
	if c.currentWatcherVersion.Swap(0) == 0 {
		return
	}
	c.requestRefresh()
}
