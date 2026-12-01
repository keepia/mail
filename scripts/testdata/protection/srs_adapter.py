"""Investigation adapter only. No production import, daemon, or key material.

Interoperability is checked against the separately compiled pinned C reference.
Length, key-retention and inner-age checks are additional parent-plan contracts.
"""
import base64
import hashlib
import hmac

DAY = 86400
ALPHABET = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"


class Defer(ValueError):
    """The entire synthetic delivery must defer before acceptance."""


def bounded(address):
    local, domain = address.rsplit("@", 1)
    if len(local.encode()) > 64 or len(address.encode()) > 254:
        raise Defer("SMTP address length")
    if not local or not domain:
        raise Defer("empty address part")
    return address


def mac(key, *parts):
    raw = "".join(parts).lower().encode("ascii")
    return base64.b64encode(hmac.digest(key, raw, hashlib.sha1)).decode()[:12]


def timestamp(now):
    day = (now // DAY) % 1024
    return ALPHABET[day >> 5] + ALPHABET[day & 31]


def check_age(stamp, now):
    if len(stamp) != 2:
        raise Defer("timestamp length")
    try:
        day = ALPHABET.index(stamp[0].upper()) * 32 + ALPHABET.index(stamp[1].upper())
    except ValueError as exc:
        raise Defer("timestamp alphabet") from exc
    if ((now // DAY) - day) % 1024 > 21:
        raise Defer("expired timestamp")


def kind(local):
    if len(local) >= 5 and local[:4].upper() in ("SRS0", "SRS1") and local[4] in "=+-":
        return local[:4].upper()
    return ""


class Adapter:
    def __init__(self, domain, current, activated, previous=None, previous_retired=None):
        self.domain, self.current, self.activated = domain, current, activated
        self.previous, self.previous_retired = previous, previous_retired

    def keys(self, now):
        if now < self.activated or now - self.activated >= 30 * DAY:
            raise Defer("stale key generation")
        keys = [self.current]
        if self.previous is not None and 0 <= now - self.previous_retired <= 21 * DAY:
            keys.append(self.previous)
        return keys

    def forward(self, address, now):
        if not address:
            return ""  # Preserve null reverse path.
        self.keys(now)
        local, domain = bounded(address).rsplit("@", 1)
        tag = kind(local)
        if tag == "SRS1":
            _, previous_domain, tail = local[5:].split("=", 2)
            rewritten = "SRS1=" + mac(self.current, previous_domain, tail) + "=" + previous_domain + "=" + tail
        elif tag == "SRS0":
            tail = local[4:]
            rewritten = "SRS1=" + mac(self.current, domain, tail) + "=" + domain + "=" + tail
        else:
            stamp = timestamp(now)
            rewritten = "SRS0=" + mac(self.current, stamp, domain, local) + "=" + stamp + "=" + domain + "=" + local
        return bounded(rewritten + "@" + self.domain)

    def reverse(self, address, now):
        local, domain = bounded(address).rsplit("@", 1)
        if domain.lower() != self.domain.lower():
            raise Defer("foreign reverse domain")
        tag = kind(local)
        try:
            if tag == "SRS0":
                digest, stamp, original_domain, original_local = local[5:].split("=", 3)
                check_age(stamp, now)
                parts = (stamp, original_domain, original_local)
                result = original_local + "@" + original_domain
            elif tag == "SRS1":
                digest, previous_domain, tail = local[5:].split("=", 2)
                if not tail or tail[0] not in "=+-":
                    raise Defer("missing inner separator")
                _, stamp, _, _ = tail[1:].split("=", 3)
                check_age(stamp, now)
                parts = (previous_domain, tail)
                result = "SRS0" + tail + "@" + previous_domain
            else:
                raise Defer("not SRS")
        except ValueError as exc:
            raise Defer("malformed SRS") from exc
        if len(digest) != 12:
            raise Defer("own hash length")
        matches = [hmac.compare_digest(mac(key, *parts).lower(), digest.lower()) for key in self.keys(now)]
        if not any(matches):
            raise Defer("invalid signature")
        return bounded(result)

    def split_delivery(self, sender, recipients, now):
        """Preflight whole fixture operation; local copies preserve envelope."""
        external = any(not local for _, local in recipients)
        rewritten = self.forward(sender, now) if external else sender
        return [(recipient, sender if local else rewritten) for recipient, local in recipients]
