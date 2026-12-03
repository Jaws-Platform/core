PYTHON ?= python3
VENV_PYTHON = .venv/bin/python
EXAMPLE = examples/docs-site
CONTRACT_EXAMPLES = vendor/contract/examples

.PHONY: demo review test setup

demo: setup
	@$(VENV_PYTHON) -m jaws_core preview \
		--platform $(CONTRACT_EXAMPLES)/platform/platform.hcl --project $(CONTRACT_EXAMPLES)/projects/docs.hcl \
		--repository example-org/product-docs --deployment publish \
		--artifact $(EXAMPLE)/artifact --inventory $(EXAMPLE)/inventory.json

review: setup
	@$(VENV_PYTHON) -m jaws_core validate --platform $(CONTRACT_EXAMPLES)/platform/platform.hcl --project $(CONTRACT_EXAMPLES)/projects/*.hcl

test: setup
	@$(VENV_PYTHON) -m unittest discover -s tests -v

setup: .venv/.dependencies-installed
	@git submodule status -- vendor/contract | grep -q '^ ' || git submodule update --init --checkout -- vendor/contract

.venv/.dependencies-installed: requirements.txt
	@test -x $(VENV_PYTHON) || $(PYTHON) -m venv .venv
	@$(VENV_PYTHON) -m pip --disable-pip-version-check install -r requirements.txt
	@touch $@
