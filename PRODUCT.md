# tama-router

## Purpose

Route Claude Code and Codex subscription traffic across multiple OAuth accounts by remaining quota, so coding work keeps going when one plan hits its limit.

## Users

Primary: a developer or small team operator who already pays for Claude and/or ChatGPT Codex plans and wants one local/self-hosted endpoint for their CLIs.

Jobs:

1. Connect subscription accounts via OAuth (paste code / redirect URL)
2. Issue client API keys for Claude Code and Codex
3. See remaining 5h / 7d usage at a glance and disable exhausted accounts
4. Copy client setup snippets and keep the router running

## Positioning

Simple self-hosted alternative to 9router / AutoRouter: authorization, endpoints, keys, and basic usage only — no analytics, no cheap/free fallback tiers, no model translation.

## Platform

web

## Stack

Plain static HTML/CSS/JS embedded in the Go binary (`internal/server/static`). No SPA framework. *(Delegated from brief: keep current stack.)*

## Accessibility

Keyboard-usable admin flows; contrast meeting WCAG AA for text and controls.

## Assumptions (inferred from project + brief)

- Single-operator admin (one `ADMIN_TOKEN`), not multi-tenant RBAC
- English UI copy for v1
- Local/dev and Docker deploy are both first-class
- Visual redesign may replace the current dark prototype entirely
