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
