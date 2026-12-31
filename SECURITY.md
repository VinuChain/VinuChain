# Security policy

This policy covers the VinuChain node (`opera`) in this repository and its consensus library,
[lachesis-base](https://github.com/VinuChain/lachesis-base).

## Report a vulnerability

**Don't open a public issue, discussion or pull request about a vulnerability.**

Report it privately on GitHub:
[**Report a vulnerability**](https://github.com/VinuChain/VinuChain/security/advisories/new).
Only you and the maintainers can see the report. You need a GitHub account.

If you can't use GitHub, write to <hello@vinuchain.org> and ask for a private contact. Don't put
details of the vulnerability in that email.

Please include:

- the version (`opera version`) or commit
- what an attacker can do, and what access they need
- the steps or code that show the problem

If the bug is in [go-vinu](https://github.com/VinuChain/go-vinu), our fork of go-ethereum, report it
[there](https://github.com/VinuChain/go-vinu/security/advisories/new). If it is in
lachesis-base, or you aren't sure, report it here.

## Test safely

Test on your own machine, on a [local fakenet](README.md#fakenet-private-testing). Don't test attacks
on mainnet, on testnet, or on a node that isn't yours.

## Supported versions

Security fixes go into the [latest release](https://github.com/VinuChain/VinuChain/releases/latest).
Older versions don't get fixes. If you run a node, keep it on the latest release.
