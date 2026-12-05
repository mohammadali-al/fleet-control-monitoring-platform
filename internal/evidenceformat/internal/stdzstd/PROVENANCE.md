# Go stdlib Zstandard decoder provenance

Upstream tag: go1.26.8
Source: https://github.com/golang/go/tree/go1.26.8/src/internal/zstd
License: https://github.com/golang/go/blob/go1.26.8/LICENSE (BSD-3-Clause).

All eight production files and LICENSE are unmodified upstream copies.

Original SHA256 digests:

- `bits.go`: `6f9235b3e7827c80606e25f9b536ebe3c88b05eb2c366139404ce146ff516f57`
- `block.go`: `7b0479fbe719c92a4112d6258c976fabbbab7c6b2cafab550f40d2e34727724f`
- `fse.go`: `3e250ec2640ac73381b4689227bbb21c2610a280022714c68ff44666510a28d0`
- `huff.go`: `5f7fbd4b3470b5620a46fd880e2a2a5530d9bdaa6d4b17afb0c24989484ae276`
- `literals.go`: `24480c9f7fc20e05dcbefd3caea5487def845b0b07e48af90047da2932753cd0`
- `window.go`: `c0fbd759f898b724e239f5b6c672399a0ec8d3f2409c93c9ec861f2672893d44`
- `xxhash.go`: `f58eec158622514c6c98672b0e278712bb99c586bcd71ec42921e4c32c54b54b`
- `zstd.go`: `c67c7b243c4b4a2c769a1696130f378264ed86975c4c0bd1fc0df5ed81c061a2`
- `LICENSE`: `911f8f5782931320f5b8d1160a76365b83aea6447ee6c04fa6d5591467db9dad`

Update: select a maintained Go tag; review source/security changes; copy these files
and LICENSE; update original digests; run GHSA/hostile regression, fuzz and CGO-off
Go1.23 Linux/Darwin builds. Keep algorithm changes upstream. The outer codec enforces
window/output/input bounds, one frame and no dictionaries. Never use klauspost decoding.
