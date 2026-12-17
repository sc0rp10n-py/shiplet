# Shiplet: deploy Git repos to your own server with Docker Compose.
# Run `make` for the list of commands.

SHELL := /usr/bin/env bash

# One command at a time, checked before anything runs.
ifneq ($(word 2,$(MAKECMDGOALS)),)
$(error Usage: make <command>, one at a time. Run make help for the list)
endif

-include .env

CADDY_DIR  ?= /opt/caddy
DATA_DIR   ?= /var/lib/shiplet
CONFIG_DIR ?= /etc/shiplet
export VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMPOSE := docker compose

unexport COMPOSE_FILE COMPOSE_PROJECT_NAME COMPOSE_PROFILES COMPOSE_ENV_FILES

# Shared by up, update and restore.
START = $(COMPOSE) build && $(COMPOSE) run --rm init && $(COMPOSE) up -d --wait && \
  { [ "$$(cat /proc/sys/net/ipv4/tcp_migrate_req 2>/dev/null || echo 1)" = 1 ] || \
    echo "Tip: new visitors can get an error during a deploy until net.ipv4.tcp_migrate_req is 1. See step 2 in README.md."; } && \
  $(COMPOSE) exec -T worker shiplet setup-code

.DEFAULT_GOAL := help
.PHONY: help init up down restart update ps logs setup-code backup restore \
        dev ui test test-e2e test-stack _check

help:
	@echo "On your machine"
	@echo "  make dev          open the dashboard with sample data"
	@echo "  make ui           build the dashboard"
	@echo "  make test         run the unit tests"
	@echo "  make test-e2e     deploy real apps in a throwaway box. CADDY_DIR="
	@echo "  make test-stack   test all of Shiplet in that box. CADDY_DIR="
	@echo
	@echo "On the server"
	@echo "  make init         create the settings. DOMAIN=, optional CADDY_DIR="
	@echo "  make up           build and start, also after changing settings"
	@echo "  make down         stop Shiplet, your apps keep running"
	@echo "  make restart      restart Shiplet"
	@echo "  make update       get the latest version and start it"
	@echo "  make ps           show if Shiplet is running"
	@echo "  make logs         follow logs. S=web|worker, default both"
	@echo "  make setup-code   print a new setup code, only before setup"
	@echo "  make backup       save the database and keys, not app data"
	@echo "  make restore      replace the database and keys. FILE="

# ---------------------------------------------------------------- server

init:
	@[ -n "$(DOMAIN)" ] || { echo "Usage: make init DOMAIN=example.com [CADDY_DIR=/opt/caddy]"; exit 2; }
	@if [ -f .env ]; then echo ".env already exists, not touching it"; exit 0; fi; \
	  sed -e "s|<your_domain_here>|$(DOMAIN)|" -e "s|^CADDY_DIR=.*|CADDY_DIR=$(CADDY_DIR)|" .env.example > .env && chmod 600 .env && \
	  echo "Created .env. Point *.$(DOMAIN) at this server, then run: make up"

up: _check
	@$(START)

down:
	$(COMPOSE) down

restart:
	$(COMPOSE) restart

update: _check
	git pull --ff-only
	@$(START)

ps:
	$(COMPOSE) ps

logs:
	$(COMPOSE) logs -f --tail=100 $(S)

setup-code:
	@$(COMPOSE) exec -T worker shiplet setup-code

# ---------------------------------------------------------------- data

backup: _check
	@mkdir -p backups && chmod 700 backups
	@umask 077; f=backups/shiplet-$$(date +%F-%H%M%S).tar.gz; \
	  $(COMPOSE) exec -T worker shiplet backup > $$f || { rm -f $$f; exit 1; }; \
	  echo "Saved $$f (contains secrets, keep it safe). App volumes are not included."

restore: _check
	@[ -f "$(FILE)" ] || { echo "Usage: make restore FILE=backups/shiplet-YYYY-MM-DD-HHMMSS.tar.gz"; exit 2; }
	$(COMPOSE) down
	$(COMPOSE) run --rm -T init restore < "$(FILE)"
	@$(START)

# ---------------------------------------------------------------- development

dev:
	cd web && pnpm install && pnpm dev:mock

ui:
	cd web && pnpm install --frozen-lockfile && pnpm build

test:
	go vet ./... && go test ./...

test-e2e:
	CADDY_REPO="$(abspath $(CADDY_DIR))" ./test/e2e/run.sh

test-stack:
	CADDY_REPO="$(abspath $(CADDY_DIR))" ./test/stack/run.sh

# ---------------------------------------------------------------- guards

_check:
	@[ -f .env ] || { echo "Missing .env, run: make init DOMAIN=example.com"; exit 1; }
	@! grep -q '<your_domain_here>' .env || { echo "Set BASE_DOMAIN in .env"; exit 1; }
	@[ -x "$(CADDY_DIR)/scripts/site.sh" ] || { echo "No Caddy repo at $(CADDY_DIR). Clone it and run make init and make up there, or set CADDY_DIR in .env"; exit 1; }
