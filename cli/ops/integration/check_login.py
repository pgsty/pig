"""Exercise PIG password storage with private, socket-only PostgreSQL and PgBouncer."""
import json
import os
import pathlib
import secrets
import shutil
import subprocess
import sys
import tempfile
import time

import yaml


def execute(*args, value=None, **kwargs):
    return subprocess.run(args, check=True, input=value, text=True,
                          stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, **kwargs).stdout


def verify_object(root, env, inventory, key, name, pool=None):
    # Run the production probe against the private database. The test user
    # already owns the database. Only let runuser invoke psql on this socket.
    wrapper = root / 'runuser'
    wrapper.write_text('''#!/bin/sh
set -eu
test "$1" = "-u" && test "$2" = "$USER" && test "$3" = "--" || exit 1
shift 3
test "$1" = "$TEST_PSQL" && test "$5" = "-h" && test "$6" = "$PGHOST" || exit 1
exec "$@"
''')
    wrapper.chmod(0o700)
    services = root / 'systemctl'
    services.write_text('''#!/bin/sh
test "$*" = "is-active pgbouncer" && kill -0 "$TEST_POOL_PID" && echo active
''')
    services.chmod(0o700)
    entries = yaml.safe_load(inventory.read_text())['all']['children']['pg-test']['vars'][key]
    declared = next(entry for entry in entries if entry['name'] == name)
    params = dict(module='pgsql', instance='pg-test-1', pg_localhost=str(root), pg_data=str(root / 'pg'),
                  pg_dbsu=env['USER'], business=key, name=name, objects=[declared], after=True,
                  remove=declared.get('state') == 'absent', pgbouncer_enabled=pool is not None)
    probe = (pathlib.Path(__file__).resolve().parents[1] / 'probe.py').read_text()
    probe = probe.replace('/etc/pgbouncer/userlist.txt', str(root / 'users'))
    child = dict(env, PATH=str(root) + os.pathsep + env['PATH'], TEST_PSQL=shutil.which('psql'),
                 TEST_POOL_PID=str(pool.pid) if pool else '')
    data = execute(sys.executable, '-c', probe, env=child, value=json.dumps(params))
    result = json.loads(data)
    assert 'SCRAM-SHA-256$' not in data and result['Verified'] and result['Ready']
    assert result['Exists'] != params['remove'] and result['role'] == 'primary'


def private_pool_tasks(root, project):
    # Keep the real userlist writer and removal task, excluding systemd and
    # Linux-only /etc ownership changes. The helper accepts a private path.
    writer = project / 'files/postgres/pgb-user'
    assert writer.is_file()
    if not shutil.which('flock'):
        # macOS has flock(2) but no flock(1). Lock the inherited descriptor.
        lock = root / 'flock'
        lock.write_text('#!' + sys.executable + '\nimport fcntl, sys\n'
                        'assert sys.argv[1:] == ["-x", "9"]\nfcntl.flock(9, fcntl.LOCK_EX)\n')
        lock.chmod(0o700)
    play = root / 'pgsql-user.yml'
    spec = yaml.safe_load(play.read_text())
    tasks = next(t for t in spec[0]['tasks'] if t.get('name') == 'refresh pgbouncer users')
    update = next((t for t in tasks['block'] if t.get('script', '').startswith('postgres/pgb-user ')), None)
    if update:
        assert '--remove' in update['script']
        target = root / 'files/postgres/pgb-user'
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy(writer, target)
        update['script'] += ' "%s/users"' % root
        tasks['block'] = [update]
    else:
        insert = next(t for t in tasks['block'] if t['name'] == 'add business users to pgbouncer')
        remove = next(t for t in tasks['block'] if t['name'] == 'remove absent business user from pgbouncer')
        assert '/pg/bin/pgb-user ' in insert['shell']
        insert['shell'] = insert['shell'].replace('/pg/bin/pgb-user', '"%s"' % writer) + ' "%s/users"' % root
        remove['lineinfile']['path'] = str(root / 'users')
        tasks['block'] = [remove, insert]
    play.write_text(yaml.safe_dump(spec, sort_keys=False))


def check_receipt(text, milestone):
    # Authentication runs without progress events too. Check the same final
    # receipt that the machine-readable CLI consumes, including no_log work.
    assert 'SCRAM-SHA-256$' not in text and 'PIG_EVENT ' not in text
    lines = [line for line in text.splitlines() if line.startswith('PIG_RECEIPT ')]
    assert len(lines) == 1
    result = json.loads(lines[0].removeprefix('PIG_RECEIPT '))
    assert result['ignored'] == 0 and list(result['hosts']) == ['192.0.2.1']
    assert milestone in result['completed']['192.0.2.1']


def apply_role(root, project, env, inventory):
    # The synthetic inventory uses local connection, no privilege escalation and
    # a private database socket. The credential path runs SQL only through stdin.
    for path in ('pgsql-user.yml', 'roles/pgsql/tasks/user.yml', 'roles/pgsql/templates/pg-user.sql',
                 'templates/pg-user.sql'):
        (root / path).parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(project / path, root / path)
    assert 'stdin:' in (root / 'roles/pgsql/tasks/user.yml').read_text()
    private_pool_tasks(root, project)
    settings = dict(ansible_connection='local', ansible_become=False, pg_localhost=str(root),
                    pg_bin_dir=str(pathlib.Path(shutil.which('psql')).parent),
                    pgbouncer_enabled=True, pg_dbsu=env['USER'], username='app')
    (root / 'ansible.cfg').write_text('[defaults]\n')
    callbacks = root / 'callback'
    callbacks.mkdir(exist_ok=True)
    shutil.copyfile(pathlib.Path(__file__).resolve().parents[1] / 'pig_receipt.py', callbacks / 'pig_receipt.py')
    child = dict(ANSIBLE_CALLBACK_PLUGINS=str(callbacks), ANSIBLE_STDOUT_CALLBACK='pig_receipt',
                 PATH=str(root) + os.pathsep + env['PATH'], HOME=str(root), ANSIBLE_LOCAL_TEMP=str(root / 'controller'),
                 ANSIBLE_REMOTE_TEMP=str(root / 'remote'), ANSIBLE_LOG_PATH='/dev/null',
                 ANSIBLE_CONFIG=str(root / 'ansible.cfg'), ANSIBLE_INVENTORY_ENABLED='yaml',
                 PYTHONDONTWRITEBYTECODE='1', LANG='en_US.UTF-8')
    # Repeat the dynamic include against the exact same declaration.
    for _ in range(2):
        result = execute('ansible-playbook', '-i', inventory, '-l', '192.0.2.1', '-e', json.dumps(settings),
                         'pgsql-user.yml', env=child, cwd=root)
        check_receipt(result, 'pg_user_create')

    return settings, child


def exercise_no_password(root, env, inventory, binary, settings, child, verifier):
    # The legacy no-password path renders a non-secret SQL file. Give that
    # file the same private scratch directory used by the database test.
    task = root / 'roles/pgsql/tasks/user.yml'
    task.write_text(task.read_text().replace('/pg/tmp/', str(root) + '/')
                    .replace("owner={{ pg_dbsu|default('postgres') }} group=postgres ", ''))
    data = yaml.safe_load(inventory.read_text())
    account = data['all']['children']['pg-test']['vars']['pg_users'][0]
    del account['password']
    account['connlimit'] = 7
    inventory.write_text(yaml.safe_dump(data))
    execute(binary, 'pgsql', 'add-user', 'nopass', '-l', 'pg-test', '-i', inventory,
            '--pgbouncer', '--no-apply', env=env)
    for role in ('app', 'nopass'):
        result = execute('ansible-playbook', '-i', inventory, '-l', '192.0.2.1', '-e',
                         json.dumps(dict(settings, username=role, pg_dbsu=env['USER'])),
                         'pgsql-user.yml', env=child, cwd=root)
        check_receipt(result, 'pg_user_create')
    actual = execute('psql', '-XAtw', env=env,
                     value="select rolpassword, rolconnlimit from pg_authid where rolname='app';")
    assert actual.strip() == verifier + '|7'
    assert execute('psql', '-XAtw', env=env,
                   value="select rolpassword is null from pg_authid where rolname='nopass';").strip() == 't'
    assert set((root / 'users').read_text().splitlines()) == {'"app" "' + verifier + '"', '"nopass" ""'}
    print('Omitted password preserved an existing verifier and left a new role without a password')


def exercise_db(root, project, env, inventory, binary, settings, child):
    # Remap only the task's remote scratch directory and file ownership.
    # All commands use our private socket with no network listener.
    paths = ['pgsql-db.yml', 'roles/pgsql/tasks/database.yml', 'templates/pg-db.sql',
             'roles/pg_monitor/tasks/register_grafana.yml', 'roles/pg_remove/tasks/grafana.yml']
    shared = 'roles/infra/tasks/deregister_grafana.yml'
    if (project / shared).is_file():
        paths.append(shared)
    for path in paths:
        (root / path).parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(project / path, root / path)
    task = root / 'roles/pgsql/tasks/database.yml'
    task.write_text(task.read_text().replace('/pg/tmp/', str(root) + '/')
                    .replace("owner={{ pg_dbsu|default('postgres') }} group=postgres ", ''))
    settings = dict(settings, dbname='labdb', pgbouncer_enabled=False)

    def sql(statement, db='postgres'):
        return execute('psql', '-XAtqw', '-v', 'ON_ERROR_STOP=1', '-d', db, env=env, value=statement).strip()

    for role in ('dbrole_admin', 'dbrole_readonly', 'dbrole_readwrite', 'dbrole_offline',
                 'dbuser_dba', 'replicator', 'dbuser_monitor'):
        sql('create role ' + role + ';')

    def apply(milestone='pg_db_create'):
        original = inventory.read_bytes()
        result = execute('ansible-playbook', '-i', inventory, '-l', '192.0.2.1', '-e', json.dumps(settings),
                         'pgsql-db.yml', env=child, cwd=root)
        check_receipt(result, milestone)
        assert inventory.read_bytes() == original
        verify_object(root, env, inventory, 'pg_databases', 'labdb')

    args = ['labdb', '-l', 'pg-test', '-i', inventory, '--no-apply']
    execute(binary, 'pgsql', 'add-db', *args, '--owner', 'app', '--connlimit', '0', env=env)
    apply()
    oid = sql("select oid from pg_database where datname='labdb';")
    assert oid and sql("select datconnlimit from pg_database where datname='labdb';") == '0'
    sql("create table sentinel(n int); insert into sentinel values(42);", 'labdb')
    apply()
    inventory.write_text(inventory.read_text().replace('connlimit: 0', 'connlimit: 7'))
    apply()
    assert sql("select oid from pg_database where datname='labdb';") == oid
    assert sql("select datconnlimit from pg_database where datname='labdb';") == '7'
    assert sql('select n from sentinel;', 'labdb') == '42'
    execute(binary, 'pgsql', 'del-db', *args, '-y', env=env)
    apply('pg_db_drop')
    assert not sql("select oid from pg_database where datname='labdb';")
    print('Database create, replay, update with OID and data retained, and absent removal passed')


def exercise_drop(root, project, env, inventory, binary, settings, child):
    drop = root / 'files/postgres/pg-drop-role'
    drop.parent.mkdir(parents=True, exist_ok=True)
    drop.write_text((project / 'files/postgres/pg-drop-role').read_text()
                    .replace('AUDIT_LOG="/tmp/', 'AUDIT_LOG="' + str(root) + '/'))
    drop.chmod(0o700)
    task = root / 'roles/pgsql/tasks/user.yml'
    task.write_text(task.read_text().replace('/pg/bin/pg-drop-role', str(drop)))
    auth = root / 'users'
    before = auth.read_bytes()
    for attempt in range(2):
        if attempt:
            # A previous attempt may have stopped between SQL and pool cleanup.
            auth.write_bytes(before)
        previous = inventory.read_bytes()
        execute(binary, 'pgsql', 'del-user', 'app', '-l', 'pg-test', '-i', inventory,
                '--no-apply', '-y', env=env)
        if attempt:
            assert inventory.read_bytes() == previous
        result = execute('ansible-playbook', '-i', inventory, '-l', '192.0.2.1', '-e',
                         json.dumps(settings), 'pgsql-user.yml', env=child, cwd=root)
        check_receipt(result, 'pg_user_drop')
        assert not execute('psql', '-XAtw', env=env, value="select 1 from pg_roles where rolname='app';").strip()
        assert auth.read_text().splitlines() == ['"nopass" ""']
        verify_object(root, env, inventory, 'pg_users', 'app')
    print('Role dropped and stale pool user removed on replay, with no ignored errors')


def login(directory, binary, project):
    root = pathlib.Path(directory)
    data = root / 'pg'
    auth = root / 'users'
    config = root / 'pool.ini'
    env = dict(PATH=os.environ['PATH'], HOME=directory, USER=os.environ['USER'], LANG='en_US.UTF-8')
    env.update(PGHOST=directory, PGPORT='5432', PGDATABASE='postgres', PGCONNECT_TIMEOUT='3')
    execute('initdb', '-D', data, '-A', 'trust', '--encoding=UTF8', '--locale=C', env=env)
    (data / 'pg_hba.conf').write_text('local all app scram-sha-256\nlocal all all trust\n')
    execute('pg_ctl', '-D', data, '-l', root / 'log', '-o',
            "-k " + directory + " -c listen_addresses='' -c log_statement=none", '-w', 'start', env=env)
    try:
        options = [[], ['--scram']]
        if project:
            options.append(['--plaintext', '-y'])
        for option in options:
            inventory = root / 'lab.yml'
            inventory.write_text('all:\n  children:\n    pg-test:\n      hosts:\n'
                                 '        192.0.2.1: {pg_seq: 1, pg_role: primary}\n'
                                 '      vars: {pg_cluster: pg-test, pg_users: []}\n')
            password = "  密码'🦊" + secrets.token_hex(12) + '  '
            execute(binary, 'pgsql', 'add-user', 'app', '-l', 'pg-test', '-i', inventory,
                    '--no-apply', '--pgbouncer', '--password-stdin', *option, value=password + '\r\n', env=env)
            saved = yaml.safe_load(inventory.read_text())['all']['children']['pg-test']['vars']['pg_users'][0]['password']
            if '--plaintext' in option:
                assert saved == password
            else:
                assert saved.startswith('SCRAM-SHA-256$') and password not in inventory.read_text()
            execute('psql', '-Xqw', '-v', 'ON_ERROR_STOP=1', env=env, value='DROP ROLE IF EXISTS app;')
            if project:
                settings, child = apply_role(root, project, env, inventory)
            else:
                execute('psql', '-Xqw', '-v', 'ON_ERROR_STOP=1', env=env,
                        value="CREATE ROLE app LOGIN PASSWORD '" + saved + "';")
            verifier = execute('psql', '-XAtw', env=env, value="select rolpassword from pg_authid where rolname='app';").strip()
            assert verifier.startswith('SCRAM-SHA-256$')
            if '--plaintext' not in option:
                assert verifier == saved
            if not project:
                auth.write_text('"app" "' + verifier + '"\n')
                auth.chmod(0o600)
            assert auth.read_text() == '"app" "' + verifier + '"\n'
            config.write_text(f"""[databases]
postgres = host={directory} port=5432
[pgbouncer]
listen_addr =
listen_port = 6432
unix_socket_dir = {directory}
auth_type = scram-sha-256
auth_file = {auth}
""")
            with subprocess.Popen(['pgbouncer', config], env=env, stdout=subprocess.DEVNULL,
                                  stderr=subprocess.DEVNULL) as pool:
                try:
                    for _ in range(100):
                        if (root / '.s.PGSQL.6432').exists():
                            break
                        time.sleep(.03)
                    for port in ('5432', '6432'):
                        result = execute('psql', '-XAtw', '-U', 'app', '-p', port, '-c', 'select current_user',
                                         env=dict(env, PGPASSWORD=password))
                        assert result.strip() == 'app'
                    verify_object(root, env, inventory, 'pg_users', 'app', pool)
                finally:
                    pool.terminate()
                    pool.wait(timeout=10)
            print('SCRAM login passed through PostgreSQL and PgBouncer', option or ['default'])
        if project:
            exercise_no_password(root, env, inventory, binary, settings, child, verifier)
            exercise_db(root, project, env, inventory, binary, settings, child)
            exercise_drop(root, project, env, inventory, binary, settings, child)
    finally:
        execute('pg_ctl', '-D', data, '-m', 'fast', '-w', 'stop', env=env)


if __name__ == '__main__':
    binary = str(pathlib.Path(sys.argv[1]).resolve())
    project = pathlib.Path(sys.argv[2]).resolve() if len(sys.argv) > 2 else None
    if project and len(sys.argv) == 3:
        # Let PIG prepare the exact project tasks, including any legacy
        # adaptations. Go owns the temporary view until this test exits.
        env = dict(os.environ, PIG_TEST_BINARY=binary, PIG_TEST_PIGSTY=str(project))
        subprocess.run(['go', 'test', '-count=1', '-v', '-run', '^TestModuleProjectLogin$', '.'],
                       env=env, cwd=pathlib.Path(__file__).resolve().parents[1], check=True)
    else:
        with tempfile.TemporaryDirectory(prefix='pig-login-', dir='/tmp') as temp:
            login(temp, binary, project)
