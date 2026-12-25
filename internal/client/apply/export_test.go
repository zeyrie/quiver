package apply

// SetAfterItem installs a hook that runs after each applied item (tests simulate interruptions with it).
func SetAfterItem(e *Engine, f func(Change) error) { e.afterItem = f }

// SetBeforeWrite installs a hook that runs just before an item is written.
func SetBeforeWrite(e *Engine, f func(Change)) { e.beforeWrite = f }
