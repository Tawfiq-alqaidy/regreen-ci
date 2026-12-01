package setup

import _ "embed"

// regreenTemplate is the regreen.yml that init writes into a repository that
// has none. A test parses it with config.ParseRepo, so it cannot drift into an
// invalid file.
//
//go:embed regreen.yml.tmpl
var regreenTemplate string
