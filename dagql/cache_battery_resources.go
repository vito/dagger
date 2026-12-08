package dagql

import "context"
import "fmt"

// BatteryRequirements returns the source's effective requirements (including
// transitive requirements), not merely the resources in its current fields.
func (c *Cache) BatteryRequirements(ctx context.Context, res AnyResult) ([]SessionResourceHandle, error) {
	c.lockGraphFor(ctx, workDependency)
	defer c.egraphMu.Unlock()
	row := res.cacheSharedResult()
	if row == nil || row.id == 0 || c.resultsByID[row.id] != row {
		return nil, fmt.Errorf("battery: detached source")
	}
	if row.requiredSessionResources == nil {
		return nil, nil
	}
	return row.requiredSessionResources.Slice(), nil
}
