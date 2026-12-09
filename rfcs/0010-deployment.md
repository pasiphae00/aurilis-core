# RFC 0010: Deployment and hosting

Status: accepted

Aurilis is software anyone can run on a server of their own, and that an operator can run
for other people. Neither case is special.

1. The repository MUST NOT assume a host, a network, a proxy, a DNS provider or a person.
   Everything of that kind is a flag to the installer or a setting in the configuration.
2. The only requirements are Linux with systemd, and a key for the model provider. A
   reverse proxy is needed for the web surface off the machine; which one is the
   operator's choice.

## Instances

3. An **instance** is one owner's assistant. The whole safety model (private data, who may
   approve, whose conversation it is) assumes one owner, so people are never mixed inside
   a daemon: hosting N people is running N instances.
4. Instance NAME has its own:
   - unix user, `aurilis-NAME`;
   - state, `/var/lib/aurilis-NAME` (mode 0700);
   - configuration and credentials, `/etc/aurilis-NAME/` (root's, readable by the instance);
   - sockets, `/run/aurilis-NAME/`;
   - service, `aurilisd@NAME`, sandboxed by systemd.
5. Instances share only the binaries. One instance's user MUST NOT be able to read
   another's state, configuration, key or sockets.
6. Each instance has its own provider key. Whether that is the owner's key or the
   operator's is a business decision, not a code path.
7. `deploy/install.sh --instance NAME` creates or upgrades one instance. It MUST be safe to
   run again: it never replaces a configuration or a key, and never touches state.
8. An upgrade replaces the binaries and restarts the instance. The database migrates
   itself forward on start (RFC 0006).

9. The installer puts the extensions shipped with Aurilis in `/usr/local/lib/aurilis/`.
   None is switched on: an instance's configuration does that. It installs `aurilis-web`
   beside the other programs and doesn't run it: an instance's pages are served from its
   daemon until the installer learns to run the pages as their own service (RFC 0008).
10. Extensions (RFC 0011) run inside the instance's service, as its user and under the same
   confinement. One that needs more (a runtime that generates code at run time, a path
   outside the state directory) needs the unit loosened for that instance by the operator.

## Not built

A front door for hosting (sign-up, billing, routing a name to an instance), per-instance
resource limits, backups, and packaging beyond a tarball.
