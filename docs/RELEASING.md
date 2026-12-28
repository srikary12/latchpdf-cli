# Merging a pull request

GitHub tests each pull request on Linux. For the Mac, run this on one, with the pull request's branch checked out
and pushed:

```bash
./mac-check.sh
```

It tests that exact commit and marks it "Tested on a Mac", which `main` requires. Run it again after any new commit.
It runs the pull request's code on your computer, so read all of someone else's first.

# Making a release

1. Through a pull request, raise `version` in `cmd/latchpdf/main.go`. Look for known security problems too,
   and raise the Go version in `go.mod` if they're fixed in a newer one:

   ```bash
   go run golang.org/x/vuln/cmd/govulncheck@latest ./...
   ```

2. On an up-to-date `main`, publish it. For version 0.1.0:

   ```bash
   gh release create v0.1.0 --repo srikary12/latchpdf-cli --target "$(git rev-parse HEAD)" --title "LatchPDF for the command line 0.1.0" --generate-notes
   ```

   Never move or reuse a version's tag. Go and Homebrew both remember what it held.

3. Update Homebrew. In [homebrew-tap](https://github.com/srikary12/homebrew-tap), change the version in the `url` of
   `Formula/latchpdf.rb`, and set `sha256` to what this prints:

   ```bash
   curl -fsSL https://github.com/srikary12/latchpdf-cli/archive/refs/tags/v0.1.0.tar.gz | shasum -a 256
   ```

4. Check that it installs:

   ```bash
   brew update && brew reinstall srikary12/tap/latchpdf && brew test latchpdf
   ```
