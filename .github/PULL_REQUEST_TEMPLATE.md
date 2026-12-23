## Summary
<!-- Briefly describe what this PR changes and why. -->

## Type of Change
- [ ] Bug fix
- [ ] New feature / engine / surface
- [ ] Refactoring / performance improvement
- [ ] Documentation / CI / build

## Verification
- [ ] `make verify` passes (`arch_check.sh` A1–A6, `go vet ./...`, `go test -race -count=1 ./...`, Web UI build)
- [ ] `cd web && npm test` passes
- [ ] `npm test --prefix npm` passes
- [ ] `bash scripts/oss_audit.sh` passes
- [ ] Added or updated deterministic unit tests covering the change
