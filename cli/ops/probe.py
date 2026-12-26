"""Read-only, bounded remote evidence. Input arrives on stdin, never via argv."""
import json
import os
import pathlib
import shutil
import subprocess
import sys

p = {k: v for k, v in json.load(sys.stdin).items() if v is not None}
module = p['module']
instance = p['instance']
out = dict(status='healthy', Ready=True, Exists=False, Verified=False)


def run(*args, env=None, stdin=None):
    proc = subprocess.run(args, input=stdin, text=True, stdout=subprocess.PIPE,
                          stderr=subprocess.DEVNULL, env=env, timeout=6)
    return proc.returncode, proc.stdout.strip()


def active(unit):
    code, state = run('systemctl', 'is-active', unit)
    if code not in (0, 3, 4) or state not in ('active', 'inactive', 'failed', 'unknown'):
        raise RuntimeError('inconclusive service state')
    return code == 0


def check(ok):
    if not ok:
        out.update(status='unhealthy', Ready=False)


def services(units):
    components = {}
    for key, unit in units.items():
        if not p.get(key + '_enabled', True):
            components[key] = 'disabled'
        else:
            ok = active(unit)
            components[key] = 'healthy' if ok else 'inactive'
            check(ok)
    out.update(components=components, Exists='healthy' in components.values())


def sql(query, database='postgres', pool=False):
    port = p.get('pgbouncer_port', 6432) if pool else p.get('pg_port', 5432)
    binary = shutil.which('psql') or '/usr/pgsql/bin/psql'
    code, data = run('runuser', '-u', p.get('pg_dbsu', 'postgres'), '--', binary,
                     '-XAtqw', '-v', 'ON_ERROR_STOP=1', '-h', p.get('pg_localhost', '/var/run/postgresql'),
                     '-p', str(port), '-d', database, stdin=query + ';\n')
    if code:
        raise RuntimeError('SQL observation unavailable')
    return data


def postgres():
    data = pathlib.Path(p.get('pg_data', '/pg/data'))
    out['Exists'] = os.path.lexists(data) or active('patroni') or active('postgres')
    if not out['Exists']:
        check(False)
        return
    role, writable, streaming = sql("select pg_is_in_recovery(), current_setting('transaction_read_only'), "
                                    "exists(select from pg_stat_wal_receiver where status='streaming')").split('|')
    out['role'] = 'replica' if role == 't' else 'primary'
    check(writable == 'off' if role == 'f' else streaming == 't')
    out['components'] = {'replication': 'streaming' if streaming == 't' else 'not_receiving',
                         'writable': 'yes' if writable == 'off' else 'no'}


def learner_status(voter, host, port, cluster, member, voters):
    # Learners reject Authenticate and the linearizable read used by
    # endpoint health. Authenticate on a voter, then query the learner
    # directly. HTTPSConnection checks the CA and hostname, never redirects.
    import http.client
    import ssl
    ctx = ssl.create_default_context(cafile='/etc/etcd/ca.crt')
    ctx.load_cert_chain('/etc/etcd/server.crt', '/etc/etcd/server.key')
    def post(ip, method, body, headers):
        client = http.client.HTTPSConnection(ip, port, context=ctx, timeout=4)
        try:
            client.request('POST', '/v3/' + method, json.dumps(body),
                           {'Content-Type': 'application/json', **headers})
            response = client.getresponse()
            if response.status != 200:
                raise RuntimeError('etcd member observation unavailable')
            return json.loads(response.read())
        finally:
            client.close()
    auth = post(voter, 'auth/authenticate',
                {'name': 'root', 'password': p.get('etcd_root_password', 'Etcd.Root')}, {})
    status = post(host, 'maintenance/status', {}, {'Authorization': auth['token']})
    header = status['header']
    leader = int(status.get('leader', 0))
    if (int(header['cluster_id']) == cluster and int(header['member_id']) == member
            and status.get('isLearner') is True and not status.get('errors')
            and int(status.get('raftAppliedIndex', 0)) > 0 and leader in voters
            and voters[leader].get('leader') == leader):
        return {'leader': leader}


def etcd():
    out['Exists'] = os.path.exists(p.get('etcd_data', '/data/etcd') + '/member') or active('etcd')
    if not out['Exists']:
        check(False)
        return
    seed = p.get('etcd_voter', p['host'])
    port = int(p.get('etcd_port', 2379))
    env = dict(os.environ, ETCDCTL_CACERT='/etc/etcd/ca.crt', ETCDCTL_CERT='/etc/etcd/server.crt',
               ETCDCTL_KEY='/etc/etcd/server.key', ETCDCTL_USER='root:' + p.get('etcd_root_password', 'Etcd.Root'),
               ETCDCTL_ENDPOINTS='https://%s:%s' % (seed, port))
    def ctl(*args):
        return json.loads(run('etcdctl', '-w', 'json', *args, env=env)[1])
    if p.get('require_auth') and ctl('auth', 'status').get('enabled') is not True:
        check(False)
        return
    members = ctl('member', 'list')
    healthy = {h['endpoint'] for h in ctl('endpoint', 'health', '--cluster') if h['health']}
    # etcdctl can return no JSON at all for "status --cluster" when a
    # single endpoint is offline. Keep all members in the voting denominator
    # but request status only from healthy, advertised client endpoints.
    advertised = {url for m in members['members'] if not m.get('isLearner') for url in m.get('clientURLs', [])}
    healthy &= advertised
    if not healthy:
        check(False)
        return
    env['ETCDCTL_ENDPOINTS'] = ','.join(sorted(healthy))
    statuses = ctl('endpoint', 'status')
    cid = members['header']['cluster_id']
    local = members['header']['member_id'] if seed == p['host'] else None
    ids = {s['Status']['header']['member_id']: s['Status'] for s in statuses
           if s['Endpoint'] in healthy and s['Status']['header']['cluster_id'] == cid}
    voters = 0
    online = 0
    out['Members'] = []
    for member in members['members']:
        mid = member['ID']
        voter = not member.get('isLearner', False)
        if not voter:
            ip = p.get('etcd_learners', {}).get(member.get('name'))
            if ip and 'https://%s:%s' % (ip, port) in member.get('clientURLs', []):
                try:
                    observed = learner_status(seed, ip, port, cid, mid, ids)
                except (OSError, RuntimeError, ValueError, KeyError):
                    # A missing learner must not erase evidence from voters.
                    observed = None
                if observed:
                    ids[mid] = observed
                    if ip == p['host']:
                        local = mid
        voters += voter
        online += voter and mid in ids
        out['Members'].append(dict(ID=str(mid), Name=member.get('name', ''), Peer=member['peerURLs'][0],
                                   Learner=not voter, Healthy=mid in ids))
        if mid == local:
            out['role'] = 'voter' if voter else 'learner'
    leader = ids.get(local, {}).get('leader')
    out.update(member_id=str(local), cluster_id=str(cid), leader=str(leader or ''),
               healthy_voters=online, quorum=voters // 2 + 1)
    check(leader in ids and local in ids and online >= out['quorum'])


def redis():
    out['Exists'] = active(instance) or os.path.exists('/etc/redis/%s.conf' % instance)
    if not out['Exists']:
        check(False)
        return
    env = os.environ.copy()
    if p.get('redis_password'):
        env['REDISCLI_AUTH'] = p['redis_password']
    def cmd(*args):
        return run(shutil.which('redis-cli') or 'valkey-cli', '--raw', '-p', str(p['port']), *args, env=env)[1]
    check(cmd('PING') == 'PONG' and active(instance))
    mode = p.get('redis_mode', 'standalone')
    if mode == 'sentinel':
        out['role'] = 'sentinel'
        check('redis_mode:sentinel' in cmd('INFO', 'server').splitlines())
        if p.get('redis_action') == 'set-sentinel' and not p['after']:
            return
        for master in p.get('redis_sentinel_monitor', []):
            address = cmd('SENTINEL', 'GET-MASTER-ADDR-BY-NAME', master['name']).splitlines()
            if master.get('remove'):
                check(not address)
            else:
                check(address == [master['host'], str(master.get('port', 6379))])
                check(cmd('SENTINEL', 'CKQUORUM', master['name']).startswith('OK'))
    else:
        info = dict(line.split(':', 1) for line in cmd('INFO', 'replication').splitlines() if ':' in line)
        role = info.get('role')
        check(role in ('master', 'slave') and (role == 'master' or info.get('master_link_status') == 'up'))
        out['role'] = 'primary' if role == 'master' else 'replica'
        declared = p.get('redis_instances', {}).get(str(p['port'])) or {}
        if mode == 'standalone':
            upstream = declared.get('replica_of')
            check((role == 'slave') == bool(upstream))
            if upstream:
                check(upstream.replace(' ', ':') == info.get('master_host', '') + ':' + info.get('master_port', ''))
        if mode == 'cluster':
            check('redis_mode:cluster' in cmd('INFO', 'server').splitlines())
        out['components'] = {'replication': 'streaming' if info.get('master_link_status') == 'up' else 'not_receiving'}
        out['has_replica'] = int(info.get('connected_slaves', '0')) > 0
        if mode == 'cluster':
            state = cmd('CLUSTER', 'INFO').splitlines()
            nodes = cmd('CLUSTER', 'NODES').splitlines()
            pairs = {line.split()[1].split('@')[0] for line in nodes if len(line.split()) > 2 and
                     'fail' not in line.split()[2] and 'handshake' not in line.split()[2]}
            check('cluster_state:ok' in state and 'cluster_slots_ok:16384' in state
                  and any('myself' in line for line in nodes))
            if 'expected_peers' in p:
                check(set(p['expected_peers']) == pairs)
            out['components']['slots'] = 'covered' if 'cluster_slots_ok:16384' in state else 'incomplete'



def business():
    name = p['name']
    user = p['business'] == 'pg_users'
    desired = next((i for i in p['objects'] if i['name'] == name), p.get('requested', {}))
    remove = p['remove']
    if user:
        query = ("select row_to_json(r) from (select rolcanlogin as login, rolcreatedb as createdb, "
                 "rolcreaterole as createrole, rolinherit as inherit, rolconnlimit as connlimit, "
                 "rolsuper as superuser, rolreplication as replication, rolbypassrls as bypassrls, "
                 "rolvaliduntil::date as expire_at, rolvaliduntil::date-current_date as expire_in, "
                 "shobj_description(oid,'pg_authid') as comment from pg_roles where rolname='%s') r" % name)
    else:
        query = ("select row_to_json(r) from (select pg_get_userbyid(datdba) as owner, datconnlimit as connlimit, "
                 "pg_encoding_to_char(encoding) as encoding, datcollate as locale, "
                 "shobj_description(oid,'pg_database') as comment from pg_database where datname='%s') r" % name)
    row = json.loads(sql(query) or '{}')
    out['Exists'] = bool(row)
    if not p['after']:
        if row and not remove and not user:
            for key in ('encoding', 'locale'):
                if key in desired and row[key] != desired[key]:
                    return
            if desired.get('template') and p.get('requested'):
                return
        if not remove and not user:
            if 'owner' in desired and desired['owner'] not in sql('select rolname from pg_roles').splitlines():
                return
            if 'template' in desired and desired['template'] not in sql('select datname from pg_database').splitlines():
                return
            available = sql('select name from pg_available_extensions').splitlines()
            if any((e if isinstance(e, str) else e['name']) not in available for e in desired.get('extensions', [])):
                return
        out['Verified'] = True
        return
    if bool(row) == remove:
        return
    if not remove:
        if any(k in desired and desired[k] is not None and desired[k] != v for k, v in row.items()):
            return
        if user:
            granted = sql("select rolname from pg_roles where pg_has_role('%s',oid,'MEMBER')" % name).splitlines()
            if any((r if isinstance(r, str) else r['name']) not in granted for r in desired.get('roles', [])):
                return
            if 'password' in desired:
                stored = sql("select rolpassword from pg_authid where rolname='%s'" % name)
                if not stored or (desired['password'].startswith('SCRAM-SHA-256$') and stored != desired['password']):
                    return
        elif desired.get('extensions'):
            installed = sql('select extname from pg_extension', name).splitlines()
            if any((e if isinstance(e, str) else e['name']) not in installed for e in desired['extensions']):
                return
    if p.get('pgbouncer_enabled', True) and desired.get('pgbouncer', not user):
        if not active('pgbouncer'):
            return
        if user:
            lines = pathlib.Path('/etc/pgbouncer/userlist.txt').read_text().splitlines()
            entries = [s for s in lines if s.startswith(('"' + name + '" ', '"' + name + '"\t'))]
            if bool(entries) == remove:
                return
            if entries and entries != ['"%s" "%s"' % (name, sql("select rolpassword from pg_authid where rolname='%s'" % name))]:
                return
        else:
            lines = sql('show databases', 'pgbouncer', True).splitlines()
            if any(s.split('|')[0] == name for s in lines) == remove:
                return
    out['Verified'] = True


def datasources():
    import base64
    import urllib.request
    import urllib.error
    creds = p.get('grafana_admin_username', 'admin') + ':' + p.get('grafana_admin_password', 'pigsty')
    for target in p['datasources']:
        name = target['instance'] + '.' + p['name']
        if p['remove'] and os.path.lexists('/infra/datasources/' + name + '.json'):
            return
        url = 'http://127.0.0.1:%s/ui/api/datasources/name/%s' % (p.get('grafana_port', 3000), name)
        req = urllib.request.Request(url, headers={'Authorization': 'Basic ' + base64.b64encode(creds.encode()).decode()})
        try:
            with urllib.request.urlopen(req, timeout=3) as response:
                if p['remove'] or json.load(response)['name'] != name:
                    return
        except urllib.error.HTTPError as e:
            if e.code != 404 or not p['remove']:
                return
    out['Verified'] = True


def cert(path, ca='/etc/pki/ca.crt'):
    return run('openssl', 'verify', '-CAfile', ca, path)[0] == 0


def proxy():
    files = list(pathlib.Path('/etc/haproxy/conf.d').glob(p['cluster'] + '-*.cfg'))
    servers = set()
    for f in files:
        for line in f.read_text().splitlines():
            fields = line.split()
            if len(fields) >= 3 and fields[0] == 'server':
                servers.add((fields[1], fields[2].split(':')[0]))
    expected = {(m['instance'], m['host']) for m in p['members']}
    if not servers or not servers.issubset(expected):
        return False
    if any((m['instance'], m['host']) not in servers for m in p['members'] if m['role'] in ('primary', 'replica')):
        return False
    return bool(files) and all(f.stat().st_size for f in files) and (
        not p.get('reload', p.get('pg_reload', True)) or active('haproxy') and
        run('haproxy', '-c', '-q', '-f', '/etc/haproxy/haproxy.cfg', '-f', '/etc/haproxy/conf.d')[0] == 0)


def verify_pg(action):
    if action in ('add-ins', 'add-cls'):
        return (out['Ready'] and (out['role'] == 'primary') == (p['pg_role'] == 'primary')
                and ('members' not in p or proxy()))
    if action in ('del-ins', 'del-cls'):
        data = pathlib.Path(p.get('pg_data', '/pg/data'))
        storage = pathlib.Path(p.get('pg_fs_main', '/data/postgres')) / 'postgres'
        if not p['keep'] and (storage.exists() or os.path.lexists(data)):
            return False
        if p.get('remove_backup') and p.get('pgbackrest_method', 'local') == 'local':
            major = str(p.get('pg_version', p.get('pg_remove_version', '')))
            if not major.isdecimal() or int(major) <= 0:
                return False
            backup = pathlib.Path(p.get('pg_fs_backup', '/data/backups')) / (p['pg_cluster'] + '-' + major)
            if os.path.lexists(backup):
                return False
        return not active('patroni') and not active('postgres') and not (data / 'postmaster.pid').exists() and data.exists() == p['keep']
    if action == 'set-svc':
        return proxy()
    if action == 'set-hba':
        if p['only'] != 'pgbouncer':
            if not os.path.isfile(os.path.join(p.get('pg_data', '/pg/data'), 'pg_hba.conf')) or sql('select count(*) from pg_hba_file_rules where error is not null') != '0':
                return False
            if p.get('pg_reload', True) and sql("select pg_conf_load_time() >= (pg_stat_file(current_setting('hba_file'))).modification") != 't':
                return False
        if p['only'] != 'postgres' and p.get('pgbouncer_enabled', True):
            return os.path.isfile('/etc/pgbouncer/pgb_hba.conf') and (not p.get('pg_reload', True) or active('pgbouncer'))
        return True
    if action == 'set-cert':
        return cert('/pg/cert/server.crt', '/pg/cert/ca.crt')
    if action == 'set-conf':
        return os.path.isfile('/pg/conf/%s.yml' % instance) and (not p.get('pg_reload', True) or active('patroni'))
    if action == 'set-ssh':
        ssh = pathlib.Path(p.get('pg_dbsu_home', '/var/lib/pgsql')) / '.ssh'
        import hashlib
        def fingerprint(encoded):
            return hashlib.sha256(encoded.encode()).hexdigest()
        out['PublicKey'] = fingerprint((ssh / 'id_ecdsa.pub').read_text().split()[1])
        out['Authorized'] = [fingerprint(line.split()[1]) for line in (ssh / 'authorized_keys').read_text().splitlines()
                             if len(line.split()) >= 2 and line.startswith('ecdsa-')]
        return out['PublicKey'] in out['Authorized']
    return False


def verify_node(action):
    if action == 'add':
        return out['Ready'] and os.path.exists('/etc/pki/ca.crt')
    if action == 'del':
        return not any(active(unit) for unit in ('node_exporter', 'vector', 'haproxy'))
    if action == 'add-pkg':
        packages = p.get('packages') or p.get('node_packages', ['openssh-server'])
        if not isinstance(packages, list) or not packages:
            return False
        if shutil.which('dpkg-query'):
            return all(run('dpkg-query', '-W', '-f=${db:Status-Status}', '--', pkg) == (0, 'installed')
                       for pkg in packages)
        return all(run('rpm', '-q', '--', pkg)[0] == 0 for pkg in packages)
    if action == 'set-cert':
        return run('openssl', 'verify', '/etc/pki/ca.crt')[0] == 0
    if action == 'set-hosts':
        lines = pathlib.Path('/etc/hosts').read_text()
        entries = p.get('node_default_etc_hosts', ['${admin_ip} i.pigsty']) + p.get('node_etc_hosts', [])
        expected = {rec.replace('${admin_ip}', p.get('admin_ip', '')) + ' # pigsty dns' for rec in entries}
        return p.get('node_write_etc_hosts', True) and expected == {line for line in lines.splitlines() if line.endswith(' # pigsty dns')}
    if action == 'set-dns':
        servers = {line.split()[1] for line in pathlib.Path('/etc/resolv.conf').read_text().splitlines()
                   if line.startswith('nameserver ') and len(line.split()) > 1}
        want = {rec.replace('${admin_ip}', p.get('admin_ip', '')) for rec in p.get('node_dns_servers', ['${admin_ip}'])}
        return p.get('node_dns_method', 'add') != 'none' and bool(want) and want.issubset(servers)
    if action == 'set-ntp':
        return p.get('node_ntp_enabled', True) and active('chronyd')
    if action == 'set-tune':
        return run('tuned-adm', 'active')[1].endswith(p.get('node_tune', 'oltp'))
    if action == 'set-repo':
        modules = p.get('modules') or p.get('node_repo_modules', 'local').split(',')
        return all(os.path.isfile('/etc/yum.repos.d/%s.repo' % m) or
                   os.path.isfile('/etc/apt/sources.list.d/%s.list' % m) for m in modules)
    return False


def verify_infra(action):
    if action == 'add':
        return out['Ready'] and out['Exists'] and cert('/etc/pki/infra.crt')
    if action == 'del':
        if any(active(unit) for unit in ('nginx', 'grafana-server', 'vmetrics', 'vlogs')):
            return False
        return not any(os.path.exists(path) for path in ('/var/lib/grafana', '/etc/grafana', '/etc/dnsmasq.d/pigsty'))
    if action == 'set-cert':
        return cert('/etc/pki/infra.crt')
    if action == 'set-nginx':
        return active('nginx') and run('nginx', '-t')[0] == 0
    if action == 'set-portal':
        return os.path.isfile(p.get('nginx_home', '/www') + '/index.html')
    if action == 'set-dns':
        return os.path.isfile('/etc/dnsmasq.d/pigsty/default') and active('dnsmasq')
    if action == 'set-env':
        return ((p['only'] == 'etcd' or os.path.isfile('/infra/conf/patronictl.yml')) and
                (p['only'] == 'patroni' or os.path.isfile('/etc/profile.d/etcdctl.sh')))
    if action == 'set-dashboard':
        return active('grafana-server') and os.path.isfile('/infra/dashboards/.pigsty-version')
    if action == 'set-repo':
        repo = pathlib.Path(p.get('repo_home', '/www')) / p.get('repo_name', 'pigsty')
        return p.get('repo_enabled', True) and any((repo / f).is_file() for f in ('repodata/repomd.xml', 'Packages', 'Packages.gz'))
    return False


def idle():
    code, state = run('systemctl', 'list-units', '--type=service', '--state=running', '--no-legend')
    if code:
        return False
    prefixes = ('patroni', 'postgres', 'redis-', 'valkey', 'etcd', 'minio', 'mysqld', 'mongod', 'kafka', 'vault')
    if module == 'node':
        prefixes += ('nginx', 'vmetrics', 'vlogs', 'grafana')
    if any(line.strip().startswith(prefixes) for line in state.splitlines()):
        return False
    code, processes = run('ps', '-eo', 'comm=')
    return code == 0 and not any(line.strip().startswith(prefixes) for line in processes.splitlines())


def delegated():
    if p['delegate'] == 'set-svc':
        return proxy()
    if p['delegate'] == 'remove-svc':
        return not any(pathlib.Path('/etc/haproxy/conf.d').glob(p['cluster'] + '-*.cfg'))
    for target in p['direct']:
        name = target['host'] if p['owner'] == 'node' else target['instance']
        kinds = ('node', 'docker', 'juice', 'ping') if p['owner'] == 'node' else [p['owner']]
        if p['delegate'] == 'register':
            if not os.path.isfile('/infra/targets/%s/%s.yml' % (p['owner'], name)):
                return False
            continue
        if any(os.path.exists('/infra/targets/%s/%s.yml' % (kind, name)) for kind in kinds):
            return False
        if p['owner'] == 'infra':
            seq = name.split('-')[-1]
            if any(os.path.exists('/infra/datasources/%s-%s.json' % (kind, seq))
                   for kind in ('vmetrics', 'vlogs', 'vtraces')):
                return False
    return True


def listening():
    import socket
    for host in ('127.0.0.1', p['host']):
        with socket.socket() as sock:
            sock.settimeout(1)
            if sock.connect_ex((host, int(p['port']))) == 0:
                return True
    return False


def redis_check():
    root = pathlib.Path(p.get('redis_fs_main', '/data/redis'))
    if str(root) == '/data':
        root = root / 'redis'
    data = root / instance
    if p.get('redis_action') in ('del-node', 'del-cls') and not p['after']:
        expected = {p['node'] + '-' + str(port) for port in p['redis_instances']}
        if root.is_symlink() or not root.is_dir() or any(child.name not in expected or child.is_symlink()
                                                        for child in root.iterdir()):
            check(False)
            return
        code, units = run('systemctl', 'list-units', '--type=service', '--state=running', '--no-legend')
        if code or any(line.split()[0][:-8] not in expected for line in units.splitlines()
                       if line.strip().startswith(p['node'] + '-')):
            check(False)
            return
    if p.get('empty'):
        out['Exists'] = (listening() or data.exists() or active(instance) or
                         os.path.exists('/etc/redis/' + instance + '.conf'))
        return
    if p.get('removed'):
        out['Verified'] = not active(instance) and not listening() and data.exists() == p['keep']
        if p['redis_action'] == 'del-ins':
            out['Verified'] &= not p.get('redis_exporter_enabled', True) or active('redis_exporter')
        else:
            out['Verified'] &= not active('redis_exporter')
        return
    redis()
    action = p.get('redis_action')
    if not action:
        return
    ok = out['Ready']
    if action in ('add-ins', 'del-ins', 'set-monitor', 'set-exporter') and (p['after'] or action.endswith('-ins')):
        ok &= not p.get('redis_exporter_enabled', True) or active('redis_exporter')
    if action == 'set-monitor' and p['after'] and p.get('vector_enabled', True):
        ok &= active('vector') and os.path.isfile('/etc/vector/redis.yaml')
    if action == 'set-conf' and not p['after'] and p.get('redis_mode') == 'cluster':
        ok &= out.get('role') == 'replica' or out.get('has_replica', False)
    if action == 'set-conf' and p['after']:
        ok &= os.path.isfile('/etc/redis/%s.conf' % instance)
    out['Verified'] = ok


def monitor():
    import re
    path = pathlib.Path('/infra/targets/redis/' + p['monitor'] + '.yml')
    if not p['ports']:
        return not path.exists()
    actual = sorted(re.findall(r'redis://([0-9.]+:[0-9]+)', path.read_text()))
    return actual == sorted('%s:%s' % (p['address'], port) for port in p['ports'])

if 'monitor' in p:
    out['Verified'] = monitor()
elif 'delegate' in p:
    out['Verified'] = delegated()
elif 'datasources' in p:
    datasources()
elif module == 'pgsql':
    if p.get('action') not in ('del-cls', 'del-ins'):
        postgres()
    if p.get('empty'):
        out['Exists'] |= os.path.exists(p.get('pg_fs_main', '/data/postgres') + '/postgres')
    if 'business' in p and out['Ready']:
        business()
elif module == 'node':
    services({'node_exporter': 'node_exporter', 'vector': 'vector'})
elif module == 'infra':
    services({'nginx': 'nginx', 'vmetrics': 'vmetrics', 'vlogs': 'vlogs', 'grafana': 'grafana-server'})
elif module == 'etcd':
    if p.get('removed'):
        out['Verified'] = not active('etcd') and os.path.exists(p.get('etcd_data', '/data/etcd')) == p['keep']
    elif p.get('empty'):
        out['Exists'] = active('etcd') or os.path.exists(p.get('etcd_data', '/data/etcd') + '/member')
    else:
        etcd()
elif module == 'redis':
    redis_check()
if p.get('preflight') == 'del':
    out['Verified'] = idle()
if 'action' in p and module in ('node', 'infra', 'pgsql'):
    out['Verified'] = {'node': verify_node, 'infra': verify_infra, 'pgsql': verify_pg}[module](p['action'])
print(json.dumps(out))
