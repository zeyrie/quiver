package apply

// RecreatesAsWritten reports whether the change only puts back, exactly, a file, symlink or directory quiver
// recorded and that is gone from disk: a create of a deleted item, of the same kind, whose desired content is
// what quiver wrote last time. Only those are repaired by `quiver doctor --fix`; drift, conflicts, adopts,
// updates, removals, blocks and config keys are never touched.
func (c Change) RecreatesAsWritten() bool {
	if c.Action != ActionCreate || !c.Recreated || c.Prev == nil || c.Item.Err != nil {
		return false
	}
	if c.Prev.Kind != c.Item.Kind {
		return false
	}
	switch c.Item.Kind {
	case KindFile, KindSymlink, KindDir:
	default:
		return false
	}
	return c.desiredHash != "" && c.desiredHash == c.Prev.Hash
}
