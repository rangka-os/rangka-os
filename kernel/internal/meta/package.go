package meta

// DataStep is a data step a package declares (contract 0004 §6.4): exactly one of the three moves, no SQL.
type DataStep struct {
	ID          string     `json:"id"`
	Since       string     `json:"since"` // the version that introduced the step
	RenameField *FieldMove `json:"rename_field,omitempty"`
	RenameModel *ModelMove `json:"rename_model,omitempty"`
	CopyField   *FieldMove `json:"copy_field,omitempty"`
}

// FieldMove names a field of a model and where it goes.
type FieldMove struct {
	Model string `json:"model"`
	From  string `json:"from"`
	To    string `json:"to"`
}

// ModelMove renames a model.
type ModelMove struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Unit sources (contract 0004 §3): a unit read from RANGKA_APPS or RANGKA_MODULES is SourceDirectory; a package unit
// carries its lock entry's source.
const (
	SourceDirectory = "directory"
	SourceBundled   = "bundled"
	SourceIndex     = "index"
	SourceLocal     = "local"
)

// PackageUnit is a unit the loader reads from the package cache through rangka.lock (contract 0004 §3, §4). pkg.Units
// builds them after re-verifying each tree; the loader never writes into Dir.
type PackageUnit struct {
	Name, Kind, Version, Tree string // Kind is KindModule or KindApp
	Dir                       string // the cache's .../unit directory (read-only)
	Source, Key               string // bundled | index | local; the key that verified ("" for an unsigned local unit)
	Detached                  bool   // in the lock's detached set: loaded, never installed (§7)
	DataSteps                 []DataStep
	Hooks                     []string
	Rangka                    string
	Changelog                 map[string]string // the manifest's changelog, by locale, for the upgrade plan (§6)
}
