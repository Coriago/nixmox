package records

import "time"

// FieldDef asks the operator for a value.
type FieldDef struct {
	Type        string `json:"type" yaml:"type"` // text, select, multiselect, boolean
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
	Values      any    `json:"values,omitempty" yaml:"values,omitempty"`
	OptionValue string `json:"optionValue,omitempty" yaml:"optionValue,omitempty"`
	OptionLabel string `json:"optionLabel,omitempty" yaml:"optionLabel,omitempty"`
	Optional    bool   `json:"optional,omitempty" yaml:"optional,omitempty"`
	Default     any    `json:"default,omitempty" yaml:"default,omitempty"`
}

// ObservationDef collects a value from the cluster, a host or a repository.
type ObservationDef struct {
	Type          string `json:"type" yaml:"type"`
	Host          string `json:"host,omitempty" yaml:"host,omitempty"`
	Repo          any    `json:"repo,omitempty" yaml:"repo,omitempty"`
	Path          string `json:"path,omitempty" yaml:"path,omitempty"`
	Cmd           string `json:"cmd,omitempty" yaml:"cmd,omitempty"`
	NoFileSystems bool   `json:"noFileSystems,omitempty" yaml:"noFileSystems,omitempty"`
}

type SopsUpdate struct {
	Key         string   `json:"key" yaml:"key"`
	AnchorValue string   `json:"anchorValue" yaml:"anchorValue"`
	Rules       []string `json:"rules" yaml:"rules"`
}

// OutputDef renders one file. Exactly one method is set.
type OutputDef struct {
	Template   string      `json:"template,omitempty" yaml:"template,omitempty"`
	Raw        string      `json:"raw,omitempty" yaml:"raw,omitempty"`
	UpdateSops *SopsUpdate `json:"updateSops,omitempty" yaml:"updateSops,omitempty"`
}

type RecipeDefinition struct {
	FlakeDir           string                    `json:"flakeDir" yaml:"flakeDir"`
	FlakeConfiguration string                    `json:"flakeConfiguration" yaml:"flakeConfiguration"`
	Fields             map[string]FieldDef       `json:"fields" yaml:"fields"`
	Observations       map[string]ObservationDef `json:"observations" yaml:"observations"`
	Outputs            map[string]OutputDef      `json:"outputs" yaml:"outputs"`
}

// Recipe is one immutable version of a reusable definition.
type Recipe struct {
	VersionRef
	Name             string           `json:"name"`
	RecipeSource     *RepoPin         `json:"recipeSource,omitempty"` // set only while tracked
	DerivedFrom      *VersionRef      `json:"derivedFrom,omitempty"`
	SourceDefinition RecipeDefinition `json:"sourceDefinition"`
	CreatedAt        time.Time        `json:"createdAt"`
}

type Observation struct {
	CollectedAt time.Time `json:"collectedAt"`
	InputHash   string    `json:"inputHash"`
	Repo        *RepoPin  `json:"repo,omitempty"`
	Host        string    `json:"host,omitempty"`
	Output      any       `json:"output"`
}

type Collected struct {
	Fields       map[string]any         `json:"fields"`
	Observations map[string]Observation `json:"observations"`
}

// Configuration is one immutable version of a deployable NixOS configuration,
// either existing in Git or realized from a recipe version.
type Configuration struct {
	VersionRef
	Name               string            `json:"name"`
	Recipe             *VersionRef       `json:"recipe,omitempty"`
	TargetRepo         RepoPin           `json:"targetRepo"`
	FlakeDir           string            `json:"flakeDir,omitempty"`
	FlakeConfiguration string            `json:"flakeConfiguration,omitempty"`
	CanRender          bool              `json:"canRender"`
	Pending            map[string]string `json:"pending,omitempty"` // field or observation -> why it blocks rendering
	Collected          *Collected        `json:"collected,omitempty"`
	CreatedAt          time.Time         `json:"createdAt"`
}

// FieldOption is a resolved choice for a select field.
type FieldOption struct {
	Value any    `json:"value"`
	Label string `json:"label"`
}

// FieldState is the form view of one recipe field for a configuration.
type FieldState struct {
	Name    string        `json:"name"`
	Type    string        `json:"type"`
	Value   any           `json:"value,omitempty"`
	Options []FieldOption `json:"options,omitempty"`
	Loading bool          `json:"loading"` // waits for an observation
	Problem string        `json:"problem,omitempty"`
}

type Rendered struct {
	FlakeDir           string            `json:"flakeDir"`
	FlakeConfiguration string            `json:"flakeConfiguration"`
	CommitSHA          string            `json:"commitSha"`
	Files              []string          `json:"files"`
	Contents           map[string]string `json:"contents"`
}
