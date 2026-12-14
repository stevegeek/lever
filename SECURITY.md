# Security policy

## Reporting a vulnerability

Report a vulnerability in Lever privately, through GitHub's private vulnerability reporting:
open the repository's **Security** tab and choose **Report a vulnerability**, or go to
https://github.com/stevegeek/lever/security/advisories/new.

Please do not open a public issue, pull request or discussion about a vulnerability. The report
and its fix stay private until a fixed release is out.

A useful report says which version you ran (`lever version`), the jail backend (Lima or
OrbStack), what an attacker controls (an agent, a web login, a message, a config file), and what
they gain.

## Supported versions

Fixes go into the latest release.

## What is in scope

What Lever's containment does and does not promise is in the
[security model](docs-site/_guides/security-model.md). A way past a boundary it claims (an agent
reading host secrets, reaching the local network, escaping its subtree, or acting with authority
it was not granted) is a vulnerability. Data an agent sends out over egress the operator allowed
is outside the model, as that document explains.
