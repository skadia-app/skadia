"""Checks for container image pins, variants and copied images."""

from .policy import (
    CI_IMAGE_RE,
    COMPOSE_FILE,
    COPY_FROM_RE,
    DEBIAN_RE,
    DOCKERFILES,
    MANUAL_MAJOR_SERVICES,
    TAG_RE,
    WORKFLOWS,
    Item,
    WatchError,
    newest,
    release,
    safe,
)
from .repository import (
    compose_ignores,
    compose_images,
    find,
    split_image,
)
from .upstream import (
    newest_tag,
    tag_family,
)


def check_compose_majors(repo, net):
    ignored = {r["name"] for r in compose_ignores(repo)}
    images = compose_images(repo)
    wanted = {}
    for service, (registry, name, tag, _) in images.items():
        short = name.removeprefix("library/")
        if short in ignored or service in MANUAL_MAJOR_SERVICES:
            wanted[short] = (service, registry, name, tag)
    missing = (ignored - set(wanted)) | (set(MANUAL_MAJOR_SERVICES) - set(images))
    if missing:
        raise WatchError(f"pin not found in {COMPOSE_FILE}: {sorted(missing)}")
    items = []
    for short, (service, registry, name, tag) in sorted(wanted.items()):
        current, latest, latest_tag = newest_tag(net, registry, name, tag)
        if latest[0] <= current[0]:
            continue
        reason = "major ignored by Dependabot" if short in ignored else "major upgrade"
        items.append(
            Item(
                f"major-{short}",
                f"{service} major",
                safe(tag),
                latest_tag,
                [COMPOSE_FILE],
                f"{reason}; stored data has to be migrated or checked by hand",
                signal=str(latest[0]),
            )
        )
    return items


def check_copied_images(repo, net):
    """COPY --from images, which Dependabot does not read."""
    compose = set(compose_images(repo).values())
    found = repo.occurrences(DOCKERFILES, COPY_FROM_RE)
    for ref, where in sorted(found.items()):
        if "$" in ref:
            raise WatchError(
                f"COPY --from={ref} in {', '.join(where)} holds a variable, "
                "so the image cannot be looked up"
            )
    items = []
    for ref, where in sorted(found.items()):
        registry, name, tag, digest = split_image(ref)
        current, latest, latest_tag = newest_tag(net, registry, name, tag)
        notes = []
        if latest > current:
            notes.append("newer COPY --from tag")
        current_text, available = tag, latest_tag
        if digest:
            upstream, _ = net.manifest(registry, name, tag)
            if upstream != digest:
                notes.append(f"the registry digest for {tag} changed to `{upstream}`")
                current_text = f"{tag}@{digest[:19]}"
                if latest == current:
                    available = f"{tag}@{upstream[:19]}"
        for host, image, other_tag, other_digest in sorted(compose, key=str):
            if (host, image) != (registry, name):
                continue
            if other_tag != tag:
                notes.append(f"{COMPOSE_FILE} uses {other_tag}")
            elif digest and other_digest and digest != other_digest:
                notes.append(f"{COMPOSE_FILE} pins a different digest `{other_digest}`")
                if current_text == available:
                    current_text, available = f"{tag}@{digest[:19]}", "check compose pin"
        if notes:
            line = ".".join(map(str, latest[:2]))
            key = f"copy-{registry}/{name}:{tag}@{digest or ''}"
            items.append(Item(key, name, current_text, available, where, "; ".join(notes), line))
    return items


def check_workflow_images(repo, net):
    """Service container images in workflows, which no updater reads."""
    compose = {(registry, name): tag for registry, name, tag, _ in compose_images(repo).values()}
    found = repo.occurrences(WORKFLOWS, CI_IMAGE_RE)
    labels = {
        "PostgreSQL": "com.timescaledb.image.postgresql.version",
        "TimescaleDB": "com.timescaledb.image.timescaledb.version",
    }
    items = []
    for ref, where in sorted(found.items()):
        registry, name, tag, digest = split_image(ref)
        reference_tag = compose.get((registry, name))
        if tag or not digest or not reference_tag:
            raise WatchError(f"unsupported CI image {ref}: expected a digest of a compose image")

        def versions(reference):
            found = net.image_labels(registry, name, reference)
            if any(label not in found for label in labels.values()):
                raise WatchError(f"{name} carries no version labels")
            return {title: safe(found[label]) for title, label in labels.items()}

        upstream, _ = net.manifest(registry, name, reference_tag)
        if digest == upstream:
            continue
        pinned, current = versions(digest), versions(reference_tag)
        items.append(
            Item(
                f"ci-{name}-{digest.removeprefix('sha256:')[:12]}",
                f"CI image {name}",
                ", ".join(f"{title} {value}" for title, value in pinned.items())
                + f"<br>`{digest[:19]}`",
                ", ".join(f"{title} {value}" for title, value in current.items())
                + f"<br>`{upstream[:19]}`",
                where,
                f"pinned by digest without a tag, compared with `{reference_tag}` "
                f"from the compose file (digest `{upstream}`)",
                # A new version line only, to keep comments rare.
                signal=".".join(current["TimescaleDB"].split(".")[:2]),
            )
        )
    return items


def check_tag_variants(repo, net):
    """A -legacycpu pin is silent when a release ships without that variant.

    Only tags of the pinned tag's shape count, so unrelated numeric tags (a date,
    a build number) do not look like a newer release.
    """
    items = []
    for service, (registry, name, tag, _) in compose_images(repo).items():
        if not tag or not tag.endswith("-legacycpu"):
            continue
        match = TAG_RE.fullmatch(tag)
        if not match:
            raise WatchError(f"{name}: unsupported image tag {tag!r}")
        prefix, current, suffix = match.groups(default="")
        shape = current.count(".") + 1
        tags = net.tags(registry, name)
        plain = tag_family(tags, prefix, suffix.removesuffix("-legacycpu"), shape)
        variant = tag_family(tags, prefix, suffix, shape)
        if release(newest(plain, name)) > release(newest(variant, name)):
            items.append(
                Item(
                    f"variant-{service}",
                    f"{service} release without -legacycpu",
                    tag,
                    safe(plain[newest(plain, name)]),
                    [COMPOSE_FILE],
                    "no -legacycpu image for this release, so no update is proposed",
                )
            )
    return items


def check_debian(repo, net):
    found = repo.occurrences(DOCKERFILES, DEBIAN_RE)
    if not found:
        return []
    listing = net.text("https://deb.debian.org/debian/dists/stable/Release")
    stable = safe(find(r"^Codename: (\S+)", listing, "Debian stable codename")[1])
    why = "release codename tag, Dependabot only updates its digest"
    return [
        Item(f"debian-{name}", "Debian base image", name, stable, where, why)
        for name, where in sorted(found.items())
        if name != stable
    ]
