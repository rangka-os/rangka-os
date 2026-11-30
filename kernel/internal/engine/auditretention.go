package engine

import (
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// AuditRetentionDays is how many days org's audit entries are kept (rangka-os#418): config.rk audit.retention_days of
// the org (orgs.<id>.config first, then the site's config.rk), else system.rk audit.retention_days, else 365; never
// below 30. Installation-wide entries (org "") follow system.rk only: they belong to the operator, not to a business.
func AuditRetentionDays(reg *meta.Registry, org string) int {
	if reg == nil {
		return store.ClampAuditRetention(0)
	}
	if org != "" {
		if n := int(toInt(reg.OrgConfig(org, "audit.retention_days"))); n > 0 {
			return store.ClampAuditRetention(n)
		}
	}
	return store.ClampAuditRetention(int(toInt(reg.SystemConfig("audit.retention_days"))))
}

// AuditRetentionDays is AuditRetentionDays on the live registry.
func (e *Engine) AuditRetentionDays(org string) int { return AuditRetentionDays(e.Reg(), org) }
