# Copyright (c) 2026 Bonez and contributors
# SPDX-License-Identifier: MPL-2.0

"""Build the release candidate packages into dist/ and prove a clean install against the offline fixture.

Usage: python3 testkit/package.py v0.1.0 [--build-only | --install-only]
--build-only builds and inspects the packages without Terraform and without running the provider.
--install-only verifies an existing dist/ against SHA256SUMS, then runs the provider and installs it.
Nothing is signed, published or uploaded.
"""

import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import threading
import zipfile
from copy import deepcopy
from pathlib import Path
from tempfile import TemporaryDirectory

from server import seed_examples, server
from terraform import ROOT, copy_example

NAME = 'terraform-provider-bonez'
SOURCE = 'registry.terraform.io/bonez-io/bonez'
PLATFORMS = ('darwin_amd64', 'darwin_arm64', 'linux_amd64', 'linux_arm64', 'windows_amd64')
MANIFEST = {'version': 1, 'metadata': {'protocol_versions': ['6.0']}}
NUMBER = r'(?:0|[1-9]\d*)'
IDENTIFIER = rf'(?:{NUMBER}|\d*[A-Za-z-][0-9A-Za-z-]*)'
# Semantic version with the v prefix of a release tag. No build metadata: GitHub renames assets that contain a plus.
TAG = rf'v{NUMBER}\.{NUMBER}\.{NUMBER}(?:-{IDENTIFIER}(?:\.{IDENTIFIER})*)?'


def require(condition, message):
    if not condition:
        raise SystemExit(f'package check failed: {message}')


def run(*args, cwd=ROOT, env=None, code=0, timeout=120):
    """Return stdout, which callers parse. When a failure is expected (code is not 0), add stderr."""
    try:
        result = subprocess.run([str(a) for a in args], cwd=cwd, env=env, text=True, stdout=subprocess.PIPE,
                                stderr=subprocess.PIPE, timeout=timeout)
    except subprocess.TimeoutExpired:
        require(False, f'{args[0]} {args[1]} did not finish in {timeout} seconds')
    require(result.returncode == code,
            f'{" ".join(map(str, args))}: exit {result.returncode}, want {code}\n{result.stdout}{result.stderr}')
    return result.stdout + result.stderr if code else result.stdout


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def build(source, tag, **extra):
    env = dict(os.environ, GORELEASER_CURRENT_TAG=tag, GOPROXY='off', **extra)
    run('goreleaser', 'release', '--snapshot', '--clean', cwd=source, env=env, timeout=900)
    sums = source / 'dist' / f'{NAME}_{tag[1:]}_SHA256SUMS'
    require(sums.is_file(), f'goreleaser did not write {sums.name}')
    return sums.read_text()


def verify_sums(dist, version, sums):
    """Return the zips by platform once the zips and the manifest in dist/ match SHA256SUMS."""
    zips = {p: dist / f'{NAME}_{version}_{p}.zip' for p in PLATFORMS}
    found = sorted(p.name for p in dist.glob('*.zip'))
    require(found == sorted(z.name for z in zips.values()), f'expected one zip each for {PLATFORMS}, found {found}')

    manifest = dist / f'{NAME}_{version}_manifest.json'
    files = {z.name: z for z in zips.values()}
    files[manifest.name] = manifest
    listed = dict(line.split()[::-1] for line in sums.splitlines())
    require(sorted(listed) == sorted(files), f'SHA256SUMS lists {sorted(listed)}, want {sorted(files)}')
    for name, path in files.items():
        require(digest(path) == listed[name], f'checksum mismatch for {name}')
    require(json.loads(manifest.read_text()) == MANIFEST, f'{manifest.name} must be {json.dumps(MANIFEST)}')
    return zips


def binary_name(version, goos):
    return f'{NAME}_v{version}' + ('.exe' if goos == 'windows' else '')


def check_packages(dist, version, sums, work):
    # Snapshot mode lists the manifest in SHA256SUMS but does not copy it to dist/.
    shutil.copy(ROOT / 'terraform-registry-manifest.json', dist / f'{NAME}_{version}_manifest.json')
    zips = verify_sums(dist, version, sums)
    for platform, path in zips.items():
        goos, goarch = platform.split('_')
        binary = binary_name(version, goos)
        with zipfile.ZipFile(path) as archive:
            names = sorted(archive.namelist())
            want = sorted(['LICENSE', 'README.md', binary])
            require(names == want, f'{path.name} contains {names}, want {want}')
            extracted = Path(archive.extract(binary, work / 'extracted' / platform))
        info = run('go', 'version', '-m', extracted)
        level = 'GOAMD64=v1' if goarch == 'amd64' else 'GOARM64=v8.0'
        for setting in (f'GOOS={goos}', f'GOARCH={goarch}', level, 'CGO_ENABLED=0', '-trimpath=true',
                        'vcs.modified=false'):
            require(f'\tbuild\t{setting}\n' in info, f'{binary} for {platform} was not built with {setting}\n{info}')
    return zips


def check_version(version, zips, host, work):
    """A misspelt -X flag builds silently, so ask the binary. Only the host's can run here."""
    require(host in zips, f'no package for this platform ({host})')
    binary = binary_name(version, host.split('_')[0])
    with zipfile.ZipFile(zips[host]) as archive:
        extracted = Path(archive.extract(binary, work / 'host'))
    extracted.chmod(0o755)
    reported = run(extracted, '-version')
    require(reported == f'{version}\n', f'{binary} reports version {reported.strip()!r}, want {version!r}')


def check_install(app, version, zips, host, work):
    mirror = work / 'mirror'
    packed = mirror / SOURCE
    packed.mkdir(parents=True)
    for path in zips.values():
        shutil.copy(path, packed)
    config = work / 'terraform.rc'
    config.write_text('provider_installation {\n  filesystem_mirror { path = ' + json.dumps(str(mirror)) + ' }\n}\n')

    url = f'http://127.0.0.1:{app.server_port}'
    env = {k: v for k, v in os.environ.items() if not k.startswith(('TF_', 'BONEZ_'))}
    env.update(BONEZ_BASE_URL=url, BONEZ_TOKEN='fixture-admin', TF_CLI_CONFIG_FILE=str(config),
               TF_INPUT='0', CHECKPOINT_DISABLE='1')

    def tf(module, *args, code=0):
        return run('terraform', *args, cwd=module, env=env, code=code)

    seed_examples(app)
    before = deepcopy((app.rows, app.rigs.rows))
    for kind, address, key in (('skill', 'bonez_skill.review', 'review-proposal'),
                               ('rig', 'bonez_rig.review', 'review-rig')):
        module = copy_example(kind, work / kind)
        main = module / 'main.tf'
        unpinned = 'source = "bonez-io/bonez" }'
        text = main.read_text()
        require(unpinned in text, f'examples/{kind}/main.tf no longer declares the provider as expected')
        main.write_text(text.replace(unpinned, f'source = "bonez-io/bonez", version = "{version}" }}'))

        tf(module, 'init')
        tf(module, 'import', address, key)
        tf(module, 'plan', '-detailed-exitcode')

        tf(module, 'providers', 'lock', f'-fs-mirror={mirror}', *[f'-platform={p}' for p in PLATFORMS])
        shutil.rmtree(module / '.terraform')
        tf(module, 'init', '-lockfile=readonly')
        tf(module, 'plan', '-detailed-exitcode')
        print(f'ok: {kind} installs {version} from the mirror, imports and plans no changes')
    require((app.rows, app.rigs.rows) == before, 'the fixture data changed')

    # The same lock file must refuse an archive whose contents changed.
    tampered = packed / zips[host].name
    with zipfile.ZipFile(zips[host]) as original, zipfile.ZipFile(tampered, 'w') as changed:
        for entry in original.infolist():
            data = original.read(entry)
            changed.writestr(entry, data + b'tampered' if entry.filename.startswith(NAME) else data)
    shutil.rmtree(work / 'skill' / '.terraform')
    output = tf(work / 'skill', 'init', '-lockfile=readonly', '-no-color', code=1)
    # Terraform wraps its diagnostics, so compare the words only.
    require("doesn't match any of the checksums" in ' '.join(output.split()),
            f'init failed for another reason than the checksum:\n{output}')
    print('ok: a tampered archive is refused')


def build_packages(tag, work):
    status = run('git', 'status', '--porcelain')
    require(not status, f'the working tree is not clean:\n{status}')
    version = tag[1:]
    sums = build(ROOT, tag)
    clone = work / 'clone'
    run('git', 'clone', '--quiet', ROOT, clone)
    again = build(clone, tag, GOCACHE=str(work / 'gocache'))
    require(sums == again, f'two builds of this commit differ:\n{sums}\n{again}')
    print('ok: a second build from a fresh clone has identical checksums')

    zips = check_packages(ROOT / 'dist', version, sums, work)
    print(f'ok: {len(zips)} archives, checksums, contents, build settings and manifest')


def sums_path(tag):
    return ROOT / 'dist' / f'{NAME}_{tag[1:]}_SHA256SUMS'


def install_packages(tag, work):
    version = tag[1:]
    dist = ROOT / 'dist'
    sums = sums_path(tag)
    zips = verify_sums(dist, version, sums.read_text())
    host = '_'.join(run('go', 'env', 'GOOS', 'GOARCH').split())
    check_version(version, zips, host, work)
    with server(0, quiet=True) as app:
        worker = threading.Thread(target=app.serve_forever, daemon=True)
        worker.start()
        try:
            check_install(app, version, zips, host, work)
        finally:
            app.shutdown()
            worker.join()


def main():
    usage = 'usage: python3 testkit/package.py v0.1.0 [--build-only | --install-only]'
    stages = {(): ('build', 'install'), ('--build-only',): ('build',), ('--install-only',): ('install',)}
    require(len(sys.argv) >= 2 and tuple(sys.argv[2:]) in stages, usage)
    tag = sys.argv[1]
    require(re.fullmatch(TAG, tag, re.ASCII), f'{tag!r} is not a release tag such as v0.1.0 or v0.1.0-rc.1')
    selected = stages[tuple(sys.argv[2:])]
    tools = {'build': ('goreleaser', 'go', 'git'), 'install': ('go', 'terraform')}
    for stage in selected:
        for tool in tools[stage]:
            require(shutil.which(tool), f'{tool} is not on PATH')
    # Checked before the cleanup below: a mistyped tag must not remove good packages.
    if 'build' not in selected:
        sums = sums_path(tag)
        require(sums.is_file(), f'{sums.name} is not in dist/; build the packages first')

    with TemporaryDirectory() as tmp:
        work = Path(tmp)
        try:
            if 'build' in selected:
                build_packages(tag, work)
            if 'install' in selected:
                install_packages(tag, work)
        except BaseException:
            # Do not leave complete-looking packages behind a failed check.
            shutil.rmtree(ROOT / 'dist', ignore_errors=True)
            raise
    print(f'ok: {tag} packages are in {ROOT / "dist"}')


if __name__ == '__main__':
    main()
