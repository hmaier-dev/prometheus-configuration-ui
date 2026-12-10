.PHONY: build test css run-dev docker

build: ## Binary bauen
	CGO_ENABLED=0 go build -o promgui .

test:
	go test ./...

css: ## Tailwind-CSS neu erzeugen (nur nötig, wenn Klassen in web/ geändert wurden)
	npx tailwindcss@3 -c tailwind.config.js -i assets/input.css -o web/static/app.css --minify

run-dev: build ## Lokal ohne Login gegen ein Repo starten: make run-dev REPO=file:///pfad/zum/repo.git
	AUTH_MODE=none DATA_DIR=./data GIT_REPO_URL=$(REPO) PROM_CONFIG_PATH=$${PROM_CONFIG_PATH:-prometheus.yml} ./promgui

docker:
	docker build -t promgui:latest .
