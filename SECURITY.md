# Security policy

Skadia is in early development, so expect security problems. It stores GPS
tracks, health data, password hashes and tokens. We recommend keeping it off
the public internet and giving access only to people you trust.

## Reporting a vulnerability

**Report privately** if someone could get around login or permissions, see or
change another user's data, get hold of passwords or tokens, run code or take
down an instance. Use
[private vulnerability reporting](https://github.com/skadia-app/skadia/security/advisories/new)
on GitHub. If that does not work, start a
[discussion](https://github.com/skadia-app/skadia/discussions) that only asks
for a private contact, without any details. If in doubt, report privately.

**Use a normal issue or pull request** for general hardening, dependency
updates and performance, as long as it does not reveal a vulnerability.

Please include:

- the commit you checked, and settings that matter for the problem
- how to reproduce it, or where it is in the code
- what an attacker could do
- whether you tried it on a running instance or only read the code

Check your findings before you send them. Unverified output from scanners or
AI tools may be closed without a reply. Put findings with the same cause into
one report and send the most serious ones first.

Test only on your own instance and with your own or invented data.

## Sending a fix

Fixes are very welcome. After submitting the report, choose **Start a temporary
private fork** in it and open the pull request there. Do not use a public pull
request or a public fork. CI does not run in private forks, so say what you
tested.

## What happens next

Skadia is maintained in spare time. Serious risks for users and their data come
first, but we cannot promise a reply or a date. Please give us reasonable time
before you publish anything, and tell us whether you want to be credited.

Fixes go to `main` only. There is no bug bounty.
