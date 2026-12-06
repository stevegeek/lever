package layout

// ProjectTierEntries are the names under a project's in-tree .scion
// directory (<tree>/.scion) that scion's broker reads as the project's
// configuration tier, ahead of the global one in ~/.scion: templates
// (pkg/config/templates.go FindTemplateInProjectPath), harness-configs
// (pkg/config/harness_config.go) and the settings file in each spelling
// koanf loads (pkg/config/koanf.go). lever writes none of them: its
// templates, harness configs and settings live in the scion user's home,
// out of every agent's reach. scion init creates templates/ empty.
var ProjectTierEntries = []string{"templates", "harness-configs", "settings.yaml", "settings.yml", "settings.json"}

// ProjectTierEmptyDirs are the ProjectTierEntries that may exist as an
// empty directory: scion init makes templates/, and an empty
// harness-configs/ configures nothing.
var ProjectTierEmptyDirs = []string{"templates", "harness-configs"}
