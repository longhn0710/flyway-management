#!/usr/bin/env python3
"""Run the real federation suite against a private, transient loopback directory."""
import base64
import hashlib
import os
from pathlib import Path
import secrets
import subprocess
import tempfile
import time

ROOT = Path(__file__).resolve().parents[2]
IMAGE = "osixia/openldap@sha256:b23155ca4217ea928f2fec86453aabf87168a221150f26bcdcef7f3a3c84d35d"
BASE = "dc=flyway,dc=lab"
DNS = "openldap.flyway-manager-identity-lab.svc.cluster.local"


def password(folder, label):
    value = secrets.token_urlsafe(32)
    (folder / (label + "-password.trimmed")).write_text(value)
    salt = secrets.token_bytes(16)
    # OpenLDAP's native salted password representation, only for ephemeral users.
    return "{SSHA}" + base64.b64encode(hashlib.sha1(value.encode() + salt).digest() + salt).decode()


def prepare(folder):
    subprocess.run([
        "openssl", "req", "-x509", "-newkey", "rsa:3072", "-nodes", "-days", "1",
        "-keyout", "tls.key", "-out", "ca.crt", "-subj", f"/CN={DNS}",
        "-addext", f"subjectAltName=IP:127.0.0.1,DNS:{DNS}",
        "-addext", "basicConstraints=critical,CA:TRUE",
    ], cwd=folder, check=True, stderr=subprocess.DEVNULL)
    (folder / "slapd.conf").write_text(f"""include /etc/openldap/schema/core.schema
include /etc/openldap/schema/cosine.schema
include /etc/openldap/schema/inetorgperson.schema
modulepath /usr/lib/openldap
moduleload back_mdb.so
pidfile /tmp/slapd.pid
argsfile /tmp/slapd.args
TLSCertificateFile /fixture/ca.crt
TLSCertificateKeyFile /fixture/tls.key
TLSCACertificateFile /fixture/ca.crt
security simple_bind=128
database mdb
directory /tmp/db
suffix "{BASE}"
rootdn "cn=admin,{BASE}"
rootpw {password(folder, 'data-root')}
access to attrs=userPassword by anonymous auth by * none
access to attrs=entryUUID by self read by dn.exact="cn=readonly,{BASE}" read by * none
access to * by users read by * none
""")
    seed = f"""dn: {BASE}
objectClass: domain
dc: flyway

dn: cn=readonly,{BASE}
objectClass: organizationalRole
objectClass: simpleSecurityObject
cn: readonly
userPassword: {password(folder, 'readonly-bind')}

dn: ou=people,{BASE}
objectClass: organizationalUnit
ou: people

dn: ou=groups,{BASE}
objectClass: organizationalUnit
ou: groups
"""
    for role in ("admin", "operator", "viewer"):
        user = f"uid=phase9-{role},ou=people,{BASE}"
        seed += f"""
dn: {user}
objectClass: inetOrgPerson
uid: phase9-{role}
sn: Acceptance
cn: Phase9 {role}
userPassword: {password(folder, 'test-' + role)}

dn: cn=flyway-{role},ou=groups,{BASE}
objectClass: groupOfNames
cn: flyway-{role}
member: {user}
"""
    (folder / "seed.ldif").write_text(seed)


def run(folder):
    prepare(folder)
    options = subprocess.check_output(["docker", "info", "--format", "{{json .SecurityOptions}}"])
    user = "0:0" if b'"name=rootless"' in options else f"{os.getuid()}:{os.getgid()}"
    container = subprocess.check_output([
        "docker", "run", "--detach", "--rm", "--user", user, "--read-only",
        "--tmpfs", "/tmp:rw,nosuid,nodev,size=64m", "--cap-drop=ALL",
        "--security-opt=no-new-privileges", "-p", "127.0.0.1:1636:6360",
        "-v", f"{folder}:/fixture:ro", "--entrypoint", "sh", IMAGE, "-ec",
        "mkdir /tmp/db; slapadd -f /fixture/slapd.conf -l /fixture/seed.ldif; "
        "exec slapd -f /fixture/slapd.conf -h ldaps://:6360 -d 0",
    ], text=True).strip()
    try:
        for _ in range(15):
            check = subprocess.run([
                "go", "run", "./scripts/identity/ldap-lab", "--operator-directory",
                folder, "--operation", "inspect",
            ], cwd=ROOT, stdout=subprocess.DEVNULL)
            if check.returncode == 0:
                break
            time.sleep(1)
        else:
            raise RuntimeError("isolated verified LDAPS bind failed")
        subprocess.run(["npm", "--prefix", "web", "run", "test:ldap"], cwd=ROOT, check=True,
                       env={**os.environ, "FWM_LDAP_LIVE": "1",
                            "FWM_LDAP_OPERATOR_DIRECTORY": str(folder)})
    finally:
        subprocess.run(["docker", "rm", "--force", container], check=True, stdout=subprocess.DEVNULL)


if __name__ == "__main__":
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix="flyway-directory-") as folder:
        run(Path(folder))
