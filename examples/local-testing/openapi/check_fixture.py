#!/usr/bin/env python3
"""Run deterministic export and compatibility checks with the built CLI."""
import json
from pathlib import Path
import subprocess
import sys
import tempfile


def main():
    binary = Path(sys.argv[1]).resolve(strict=True)
    here = Path(__file__).resolve().parent
    source = here / 'collections.json'
    baseline = here / 'openapi-v1.json'
    with tempfile.TemporaryDirectory(prefix='novabase-openapi-') as temp:
        root = Path(temp)
        absent = root / 'no-db'
        def run(*args):
            return subprocess.run([binary, *args, '--dir', absent], capture_output=True, cwd=root)
        def export(path):
            result = run('openapi', 'export', '--collections', path, '--version-label', '1.0.0')
            assert result.returncode == 0, result.stderr.decode()
            return result.stdout
        fresh = export(source)
        assert fresh == export(source), 'export is not deterministic'
        current = root / 'generated.json'
        current.write_bytes(fresh)
        result = run('openapi', 'check', '--baseline', baseline, current)
        assert result.returncode == 0, result.stderr.decode()
        contract = json.loads(fresh)
        assert 'internalNote' not in contract['components']['schemas']['orders']['properties']
        contract['paths'].pop('/api/collections/orders/records')
        current.write_text(json.dumps(contract))
        result = run('openapi', 'check', '--baseline', baseline, current)
        assert result.returncode != 0 and b'potential breaking OpenAPI drift' in result.stderr
        assert not absent.exists(), 'offline commands unexpectedly created a database'
        print('PASS OpenAPI: deterministic versioned export, hidden field omitted, baseline accepted, removed route rejected, no database created')


if __name__ == '__main__':
    main()
