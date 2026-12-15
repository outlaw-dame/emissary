# tests

Regression tests that pin what every form POST in every template does to the object it edits. They cover the whole chain at once: the template definitions, Emissary's model objects, and the `form`, `schema`, `mapof`, and `sliceof` packages beneath them. A change anywhere in that chain that alters a stored value fails a test here, even when every package's own tests still pass.

## Running

```sh
go test ./tests                                  # compare against the golden files
go test ./tests -update                          # rewrite the golden files from current behavior
go test ./tests -run '^$' -fuzz FuzzFormPosts    # post arbitrary text into every pinned form
go test ./tests -run '^$' -fuzz FuzzSetData      # the same, through every set-data step
```

Run `-update` only on purpose, and review the diff of `testdata/` as part of the change that caused it.

### Sibling packages

`atlas`, `bandwagon`, and `qwertylicious` live in their own repositories, and the goldens are only valid for the commits listed in [`siblings.txt`](siblings.txt). Fetch exactly those commits with:

```sh
tests/fetch-siblings.sh                                  # into the directory that holds your emissary checkout
SIBLINGS_DIR=/some/dir tests/fetch-siblings.sh           # or somewhere else
SIBLINGS_DIR=/some/dir go test ./tests                   # tell the tests where they are
```

| Variable | Effect |
| --- | --- |
| `SIBLINGS_DIR` | Where the tests look for the checkouts (default `../..`, beside `emissary`). The fetch script writes to the same place. |
| `REQUIRE_SIBLINGS=1` | A missing sibling fails the suite instead of skipping it. CI sets this, so a broken fetch cannot turn the suite into skips. |
| `FORCE=1` | Lets the fetch script move an existing git checkout to the pinned commit. A directory that is not a git checkout is never touched. |

Without the siblings the tests that need them skip, and everything else still runs. A sibling that is a git checkout must sit on its pinned commit (`TestSiblings_AtPin`); a copy without `.git` is accepted locally because its commit cannot be read. The three repositories (`EmissarySocial/atlas`, `EmissarySocial/bandwagon`, `outlaw-dame/qwertylicious`) are public, so the script and the CI step clone them with no token. If one is made private, renamed or deleted, the fetch fails and so does every CI run, so change this file and `siblings.txt` together with any such change. A pinned commit stays fetchable only while GitHub keeps it reachable, so a pin that was force-pushed away has to be moved.

The script retries a fetch (four tries, with waits of 2, 4 and 8 seconds) only for a network fault, a timeout or a 5xx answer. A commit the server does not have, a 404 or 403, a login request, or an error it does not recognize fails on the first try, because trying again cannot help (`TestFetchScript_RetriesOnlyWhatRetryingCanFix` runs the script against a fake `git` for each kind). The CI step also has its own `timeout-minutes` of 5.

The script checks every line of `siblings.txt` (lowercase name, `https://github.com/<owner>/<repo>.git`, 40 hex character commit) before it fetches anything.

### Bumping a pin

1. Find the new commit: `gh api repos/<owner>/<repo>/commits/<branch> --jq .sha`.
2. Put the full SHA in `siblings.txt`.
3. Move your checkout: `FORCE=1 tests/fetch-siblings.sh`.
4. Regenerate: `go test ./tests -update`, then read the whole `testdata/` diff. Keep only changes the new commit explains.
5. Commit `siblings.txt` and `testdata/` together.

`bandwagon` is held at `d648138`. Its `main` (`fb3dfc1`) uses a template step that Emissary does not have yet, so its templates do not load against this tree. Move the pin once Emissary supports that step.

## What is pinned

Each **template group** is one deployment: Emissary's own templates, plus one package. A package that is not checked out (see [Sibling packages](#sibling-packages)) is skipped, or fails the run when `REQUIRE_SIBLINGS=1`.

| Group | Locations, in load order |
| --- | --- |
| `emissary` | `_embed/templates` |
| `atlas`, `bandwagon`, `qwertylicious` | `_embed/templates`, then `../<package>` |

Each group is loaded by the production `service.Template`, `Theme`, `Widget`, and `Registration` services, wired the way `server/factory_core.go` wires them, so inheritance and overrides match a running server.

Every step that applies POSTed values through the form or schema packages becomes a **case**:

| Step | Applies the POST with |
| --- | --- |
| `edit` | `form.SetURLValues` on the builder's object |
| `add` | `schema.Set` of every key, as a `[]string` |
| `edit-table` | `schema.Set` of each column, for `?edit=` rows 0 to 16, `-1`, and `first` |
| `read-form` | `schema.Set` into a new `mapof.Any`, then `Validate` |
| `edit-template` | `schema.Set` of a template ID that passes the step's allow-list |
| `edit-widget` | `form.SetURLValues` on each widget definition's data |
| `edit-registration` | `schema.SetURLValues` on each registration's data |

Each case runs inside the object and schema its builder would provide: the template's schema for Stream templates, the model's schema for every other builder, and each visible theme in turn for Domain templates. Steps nested in `as-modal`, `if`, `with-draft`, and the model `with-*` steps run in their sub-builder's context.

Each case posts four **scenarios**: `typical` values, `empty` strings, `hostile` input (markup, bad formats, over-long text), and `absent` (nothing posted). For each, the golden file records the error, every stored value that changed (read through BSON, as `type value`), and the Go type left at each posted path.

## Files

| File | Holds |
| --- | --- |
| `loader_test.go` | Template groups and the production loader |
| `siblings_test.go` | Where the sibling checkouts are, and checks of `siblings.txt`, the fetch script, and each checkout's commit |
| `contexts_test.go` | The object and schema each builder provides |
| `cases_test.go` | The step walker, and one reproduction per step kind |
| `values_test.go` | The four scenarios |
| `snapshot_test.go` | Results: BSON snapshots, diffs, and types |
| `formposts_test.go` | `TestFormPosts` and the golden files |
| `setdata_test.go` | `TestSetData`, which pins every `set-data` step |
| `emulation_test.go` | `TestEmulatedSources`, which detects changes to the reproduced code |
| `uploadmultiple_test.go` | `TestUploadMultiple_WidgetAndStepAgree`, which, in every template holding an `edit-attachments` step, links each `html-remote` element's `url` to an action on that template holding the step, and checks that a create form's URL is the parent's add naming an action its `create` includes, which is what lets the element reach the step before the Save and what adopts the staged files at the Save |
| `fuzz_test.go` | `FuzzFormPosts` and `FuzzSetData` |
| `testdata/*.golden.json` | Form POSTs, one file per group, plus the source fingerprints |
| `testdata/*.setdata.golden.json` | `set-data` steps, one file per group |

Each golden file also has an `inventory`: every POST-reading step that is not pinned, and why.

## set-data

`TestSetData` pins every `set-data` step: in template actions, registration actions, `add` defaults, and widget `saveSteps` (in the Widget builder's context). Each step runs under `GET` (its `from-url`, `values`, and `defaults`) and `POST` (adding `from-form`), in five scenarios:

| Scenario | Request | `values` templates render as |
| --- | --- | --- |
| `literal` | nothing | the template run with no data |
| `typical`, `empty`, `hostile` | as for form POSTs | the same kind of text |
| `prefilled` | nothing | the template run with no data, against an object that already holds a value at every path the step writes |

`prefilled` is what shows whether `defaults` keep an existing value.
