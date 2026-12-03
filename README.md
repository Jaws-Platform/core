[![JAWS](https://raw.githubusercontent.com/Jaws-Platform/jaws-branding/main/assets/banner/jaws-readme-banner.png)](https://github.com/Jaws-Platform)

# core

[![GitHub release](https://img.shields.io/github/v/release/Jaws-Platform/core?label=release)](https://github.com/Jaws-Platform/core/releases/latest)
[![CI](https://github.com/Jaws-Platform/core/actions/workflows/ci.yml/badge.svg?event=pull_request)](https://github.com/Jaws-Platform/core/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](https://github.com/Jaws-Platform/core/blob/main/LICENSE)

JAWS Core validates platform and project HCL declarations against the pinned JAWS contract and previews site changes from a local build artifact and inventory.

## Run a preview

From a clean checkout with Git, Make and Python 3.11 or newer on macOS or Linux, run:

```sh
make demo
make review test
```

Setup creates a local Python environment and fetches the public contract submodule. Core uses both schemas from [v0.3.0](https://github.com/Jaws-Platform/contract/releases/tag/v0.3.0), pinned to `924a5733a00b34ad7ce7234a1d1fea78b23aebc6`. The first setup needs network access. Preview reads local inputs and requires no AWS credentials.

The demo uses the released docs project and a synthetic build and inventory. The site owns its index and stylesheet. Its existing operator notes stay protected.

```text
add        assets/site.css
overwrite  index.html
retain     retained/notes.txt
```

To use your own declarations and artifact after setup, substitute your paths and repository identity in this example.

```sh
.venv/bin/python -m jaws_core preview \
  --platform vendor/contract/examples/platform/platform.hcl \
  --project vendor/contract/examples/projects/docs.hcl \
  --repository example-org/product-docs --deployment publish \
  --artifact examples/docs-site/artifact --inventory examples/docs-site/inventory.json
```

The repository argument simulates caller identity for this local preview. Exit status 0 means the plan completed, 1 means an ownership conflict and 2 means invalid inputs or an unsupported operation. Use `make review` to validate the projects included in the pinned contract. [Public fixture](examples/docs-site) · [Contribution guide](CONTRIBUTING.md)
