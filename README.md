# LatchPDF for the command line

Unlock, merge, edit, compress, sign and check PDFs on macOS and Linux. Your files stay on your computer:
nothing is uploaded, and the program never goes online.

This is the command line version of the [LatchPDF app for Mac](https://latchpdf.com).

## Install

With [Homebrew](https://brew.sh), on a Mac or Linux:

```bash
brew install srikary12/tap/latchpdf
```

Or with [Go](https://go.dev/dl/) 1.27.5 or later:

```bash
go install github.com/srikary12/latchpdf-cli/cmd/latchpdf@latest
```

If your terminal then can't find `latchpdf`, add Go's folder to your `PATH`:

```bash
export PATH="$PATH:$(go env GOPATH)/bin"
```

Both build it on your computer, which takes a minute or so. The first command you run takes a second or two
longer, while the PDF engine is prepared.

## What it does

| Command | Example |
| --- | --- |
| `info` | `latchpdf info report.pdf` |
| `unlock` | `latchpdf unlock statement.pdf` |
| `protect` | `latchpdf protect report.pdf` |
| `merge` | `latchpdf merge contract.pdf:1-3,5 photo.jpg appendix.pdf -o all.pdf` |
| `pages` | `latchpdf pages scan.pdf --remove 2,7-` or `--keep 3,1-2` |
| `rotate` | `latchpdf rotate scan.pdf --by 90 --pages 1-3` |
| `text` | `latchpdf text form.pdf "12 March 2026" --at 120,300` |
| `highlight` | `latchpdf highlight contract.pdf --find "termination"` |
| `redact` | `latchpdf redact letter.pdf --find "Jane Doe"` |
| `erase` | `latchpdf erase form.pdf --box 100,200,150,20` |
| `draw` | `latchpdf draw plan.pdf --line "50,50 200,120"` |
| `compress` | `latchpdf compress scan.pdf --size 2MB` |
| `sign` | `latchpdf sign contract.pdf --at 350,700 --digital` |
| `verify` | `latchpdf verify contract.pdf` |

`signatures`, `certificates` and `signers` manage what's saved for signing. Run `latchpdf help COMMAND`
for every option.

Results are saved next to the original with a new name, such as `statement (unlocked).pdf`. The original
isn't changed, and an existing file isn't replaced unless you add `--force`. Use `-` as a file name to
connect commands:

```bash
latchpdf pages scan.pdf --keep 1-3 -o - | latchpdf compress - -o small.pdf
```

Positions are in points (72 to an inch) from the top left of the page as you see it. `latchpdf info` shows
each page's size.

### Passwords

You're asked for passwords when they're needed. In scripts, use `--password-file` or `--password-stdin`.
They aren't accepted as plain options, because other programs on the computer can see those.

### Redacting

`redact` and `erase` turn each page they touch into a picture, so what was underneath is really gone from
that page. You're warned if the words also appear elsewhere in the file, such as in a bookmark. Words in
photos and scans can't be found with `--find`. Always look at the result before sharing it.

## Signing

Place a signature people can see:

```bash
latchpdf signatures add me --image signature.jpg
```

```bash
latchpdf sign contract.pdf --at 350,700
```

Add a digital signature, which shows who signed and whether the file changes later:

```bash
latchpdf certificates create "Your Name"
```

```bash
latchpdf sign contract.pdf --digital --reason "I approve this contract"
```

You can use a company certificate instead with `--p12 certificate.p12`.

By default the signature is *hybrid*: a standard signature, plus an experimental
[ML-DSA-65](https://github.com/srikary12/latchpdf/blob/main/docs/SIGNATURES.md) one designed to withstand
quantum computers. LatchPDF checks both parts. Other apps check the standard one and ignore the rest.

`latchpdf verify` says whether a file changed and who signed it. A certificate someone made themselves can
carry any name, so ask them for their fingerprint, by phone or face to face, then record it:

```bash
latchpdf signers remember contract.pdf --fingerprint "11C4 E3A7 ..."
```

Checks happen offline, so they don't cover certificates that were cancelled, or timestamps.

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Done |
| 1 | It didn't work |
| 2 | Finished, but needs a look: a size couldn't be reached, redacted words remain elsewhere in the file, or a PDF isn't signed, its signer isn't confirmed, or it changed afterwards |
| 3 | A signature is false, or the signed content was changed |
| 64 | The command wasn't understood |

## Differences from the app

- Keys for certificates made here are in files only you can read, encrypted with your password. The app
  keeps its keys in the Mac's security chip, so the two can't share certificates. Each can check files the
  other signed.
- HEIC photos can't be opened. Save them as JPEG or PNG first.
- Text in scripts that join or rearrange letters, such as Arabic and Hindi, can't be written yet.
- Text you add becomes part of the page.

Certificates, signatures and remembered signers are kept in `~/Library/Application Support/latchpdf` on a
Mac and `~/.config/latchpdf` on Linux. Set `LATCHPDF_HOME` to use another folder.

## Building it yourself

```bash
go build ./cmd/latchpdf
```

```bash
go test ./...
```

Please [report problems](https://github.com/srikary12/latchpdf-cli/issues) without attaching private files.

## Licence

[MIT](LICENSE). It includes other open source software, listed in [THIRD_PARTY.md](THIRD_PARTY.md).
