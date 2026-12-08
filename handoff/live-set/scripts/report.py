"""Report measured fractions, endpoint slopes and estimated costs; stdlib only."""
import csv
import json
from pathlib import Path

root = Path(__file__).resolve().parents[1] / 'data'
keys = ['S', 'L1', 'L2', 'L2cut', 'X', 'Xp', 'Xf']
groups = {}
with (root / 'points.tsv').open() as f:
    for row in csv.DictReader(f, delimiter='\t'):
        groups.setdefault(row['workload'], []).append(row)
for name in ['0', 'edit', 'end']:
    d = json.loads((root / f'strict-{name}.json').read_text())
    groups.setdefault('W1-strict', []).append(dict(d, step=d['llm_fields'].get('withResponse', 0), L2cut=d['L2p'], HeapMiB=d['heap_MiB']))
for name, rows in groups.items():
    print('\n', name)
    print('|step|S|L1/S %|L2/S %|cut/S %|X/S %|Xp/S %|Xf/S %|records|HeapAlloc MiB|')
    for r in rows:
        assert int(r['S']) == int(r['L1']) + int(r['X']) and int(r['X']) == int(r['Xp']) + int(r['Xf'])
        print('|', r['step'], '|', r['S'], '|', ' | '.join(f'{100*int(r[k])/int(r["S"]):.2f}' for k in keys[1:]), '|',r['records'],'|',r['HeapMiB'],'|')
    a,b = (rows[1], rows[-2]) if name in {'W2','W3'} else (rows[0], rows[-1])
    delta = int(b['step'])-int(a['step'])
    print('slopes (%s..%s); results/step; estimated decimal kB/step @ 4.7 kB/result' % (a['step'],b['step']))
    for k in keys:
        slope = (int(b[k])-int(a[k]))/delta
        print(k, f'{slope:.2f}',f'{4.7*slope:.1f}')
