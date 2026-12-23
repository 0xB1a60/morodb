package locker

// SetWatcher sets the lowest version the watcher of the instance still needs, the scheduler writes it to the locker
// in the background
func (c *Client) SetWatcher(version uint64) {
	c.currentWatcherVersion.Store(version)
	c.needsCleanup.Store(true)
	c.requestRefresh()
}

func (c *Client) RemoveWatcher() {
	if c.currentWatcherVersion.Swap(0) == 0 {
		return
	}
	c.requestRefresh()
}
