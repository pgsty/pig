"""Ansible v2 notification callback. No imports beyond Ansible and the stdlib."""
import fcntl
import json
import os
import re
import socket

from ansible.plugins.callback import CallbackBase


def node_label(value):
    if (isinstance(value, str) and len(value) <= 63 and not SENSITIVE.search(value)
            and re.match(r'^[A-Za-z0-9][A-Za-z0-9.-]*\Z', value)):
        return value
    return ''


def host_target(host, name):
    # Pigsty normally keys hosts by IP. For aliases, use only a literal
    # host-level ansible_host. Never resolve DNS, templates or extra facts.
    if name == 'localhost':
        return name
    for value in (name, (getattr(host, 'vars', None) or {}).get('ansible_host')):
        if not isinstance(value, str) or len(value) > 45:
            continue
        try:
            socket.inet_pton(socket.AF_INET6 if ':' in value else socket.AF_INET, value)
            return value
        except (OSError, ValueError):
            pass
    return node_label(name)


SENSITIVE = re.compile(r'password|passwd|pgpass|secret|token|credential|authorization|bearer |private[_-]|dbuser\.|://|[a-zA-Z0-9_]{48,}', re.I)


def source_fields(obj):
    # Read the declaration rather than get_name(), which can include a role
    # prefix, rendered inventory values or arguments of an unnamed task.
    source = getattr(obj, 'get_ds', lambda: None)()
    return source if isinstance(source, dict) else {}


def source_name(source):
    name = source.get('name')
    if (isinstance(name, str) and len(name) <= 320 and not SENSITIVE.search(name)
            and re.match(r'^[\w .,+&/(){}|:-]+\Z', name)):
        return name
    return ''


def task_tag(source, fallback):
    tags = source.get('tags') or ()
    if isinstance(tags, str):
        tags = tags.split(',')
    if isinstance(tags, (list, tuple)):
        for tag in tags:
            if not isinstance(tag, str):
                continue
            tag = tag.strip()
            if (tag not in ('always', 'never', 'all') and not SENSITIVE.search(tag)
                    and re.match(r'^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,62}\Z', tag)):
                return tag
    return fallback


def item_part(value):
    if isinstance(value, int):
        value = str(value)
    if (isinstance(value, str) and len(value) <= 2048 and not SENSITIVE.search(value)
            and re.match(r'^[\w .,+/~*-]+\Z', value) and not value.startswith('//')):
        return value.strip()
    return ''


def item_text(task, action, data):
    # An apparently harmless name, path or key can be rendered from a secret.
    # Require a literal declaration, except for Pigsty's package list template.
    var = data.get('ansible_loop_var', 'item')
    if not isinstance(var, str) or SENSITIVE.search(var):
        return ''
    item = data.get(var)
    source = source_fields(task)
    items = source.get('loop', source.get('with_items'))
    if (action in ('shell', 'command') and source.get('name') == 'download repo packages'
            and items == "{{ lookup('template', 'packages.j2').splitlines() | reject('equalto', '') | list }}"):
        return item_part(item)
    if not isinstance(items, list) or item not in items:
        return ''
    if isinstance(item, dict):
        src, dest = item_part(item.get('src')), item_part(item.get('dest'))
        label = ' -> '.join(part for part in (src, dest) if part)
        for key in ('path', 'name'):
            if not label:
                label = item_part(item.get(key))
        if label:
            for key in ('state', 'mode', 'owner', 'group', 'port'):
                part = item_part(item.get(key))
                if part:
                    label += ' ' + key + '=' + part
        return label
    if isinstance(item, list) and action in ('package', 'dnf', 'apt', 'yum'):
        item = ' '.join(item) if all(isinstance(part, str) for part in item) else ''
    return item_part(item)


def result_fields(task, action, data):
    fields = {}
    loop = data.get('ansible_loop')
    if isinstance(loop, dict) and isinstance(loop.get('length'), int) and 0 < loop['length'] <= 10**9:
        fields['length'] = int(loop['length'])
    rc = data.get('rc')
    status = data.get('status', data.get('status_code'))
    size = data.get('size')
    state = data.get('state')
    if action in ('command', 'shell', 'raw', 'script') and isinstance(rc, int) and -255 <= rc <= 255:
        fields['rc'] = int(rc)
    elif action in ('uri', 'get_url') and isinstance(status, int) and 100 <= status <= 599:
        fields['http'] = int(status)
    elif action in ('copy', 'template', 'get_url') and isinstance(size, int) and 0 <= size < 2**63:
        fields['bytes'] = int(size)
    elif action in ('systemd', 'systemd_service', 'service') and state in ('started', 'stopped', 'reloaded', 'restarted'):
        fields['state'] = state
    elif action in ('package', 'apt', 'dnf', 'yum') and data.get('msg') == 'Nothing to do':
        fields['state'] = 'current'
    if action in ('copy', 'template', 'file', 'get_url'):
        path = item_part(data.get('dest') or data.get('path'))
        args = source_fields(task).get(task.action)
        if path.startswith('/') and isinstance(args, dict) and path in (args.get('dest'), args.get('path')):
            fields['path'] = path
    return fields


def static_tasks(block):
    # Block.get_tasks() is absent on older controllers, including core 2.12.
    from ansible.playbook.block import Block
    for section in (block.block, block.rescue, block.always):
        for item in section:
            if isinstance(item, Block):
                for task in static_tasks(item):
                    yield task
            # 2.9/2.10 insert meta barriers without an implicit flag.
            elif not getattr(item, 'implicit', item.action == 'meta'):
                yield item


class CallbackModule(CallbackBase):
    CALLBACK_VERSION = 2.0
    CALLBACK_TYPE = 'notification'
    CALLBACK_NAME = 'pig_progress'

    def __init__(self):
        super(CallbackModule, self).__init__()
        self.labels = json.loads(os.environ['PIG_DEPLOY_LABELS'])
        self.hosts = {}
        self.seq = 0
        self.plan = {}
        self.positions = {}
        self.max_event = min(4095, os.fpathconf(3, 'PC_PIPE_BUF'))
        # One small atomic write per event. A stalled UI must never stall a play.
        fcntl.fcntl(3, fcntl.F_SETFL, fcntl.fcntl(3, fcntl.F_GETFL) | os.O_NONBLOCK)
        fcntl.fcntl(3, fcntl.F_SETFD, fcntl.FD_CLOEXEC)

    def emit(self, kind, **fields):
        self.seq += 1
        try:
            fields.update(kind=kind, seq=self.seq)
            body = json.dumps(fields, ensure_ascii=False, separators=(',', ':')).encode('utf-8')
            # Stay within one atomic pipe write, even on macOS (512 bytes).
            for key in ('message', 'path', 'item', 'name'):
                excess = len(body) + 1 - self.max_event
                if excess <= 0:
                    break
                if fields.get(key):
                    raw = fields[key].encode('utf-8')
                    fields[key] = raw[:max(0, len(raw)-excess-3)].decode('utf-8', 'ignore') + '…'
                    body = json.dumps(fields, ensure_ascii=False, separators=(',', ':')).encode('utf-8')
            if len(body) + 1 <= self.max_event:
                os.write(3, body + b'\n')
        except OSError:
            pass

    def host_event(self, kind, host, nodename='', **fields):
        name = host.get_name()
        if name not in self.hosts:
            target = host_target(host, name)
            node = node_label((getattr(host, 'vars', None) or {}).get('nodename'))
            if not node and target != name:
                node = node_label(name)
            self.hosts[name] = (len(self.hosts) + 1, target, node)
        number, target, node = self.hosts[name]
        if nodename:
            node = nodename
            self.hosts[name] = (number, target, node)
        variables = getattr(host, 'vars', None) or {}
        direct = target == name and all(variables.get(k, name) == name for k in ('ansible_host', 'ansible_ssh_host'))
        self.emit(kind, host=number, target=target, node=node, direct=direct, **fields)

    def v2_playbook_on_start(self, playbook):
        # Index already loaded blocks once. Never render templates, resolve
        # inventory again or expand a dynamic include just to count tasks.
        total = 0
        try:
            for play in playbook.get_plays():
                positions = {}
                base = total
                for block in play.compile():
                    for task in static_tasks(block):
                        total += 1
                        positions[task._uuid] = total
                self.plan[play._uuid] = (base, total, positions)
        except Exception:
            # A changed Ansible API costs us the denominator, never the run.
            self.plan = {}
            total = 0
        self.emit('start', total=total)

    def v2_playbook_on_play_start(self, play):
        base, end, self.positions = self.plan.get(getattr(play, '_uuid', None), (0, 0, {}))
        self.emit('play', label=play.name if play.name in self.labels else '', name=source_name(source_fields(play)),
                  position=base, end=end,
                  parallel=play.strategy not in ('linear', 'ansible.builtin.linear'))

    def v2_playbook_on_no_hosts_matched(self):
        self.emit('empty')

    def v2_playbook_on_task_start(self, task, is_conditional=False):
        # Never call get_name(): unnamed tasks may include module parameters.
        position = self.positions.get(getattr(task, '_uuid', None), 0)
        if task.no_log:
            self.emit('task', label='private', position=position)
            return
        tags = task.tags or ()
        label = next((key for key in self.labels if key in tags), '')
        source = source_fields(task)
        name = source_name(source)
        if not source and task.name in self.labels:
            name = task.name
        action = (task.action or '').split('.')[-1]
        self.emit('task', label=label, name=name, tag=task_tag(source, label), position=position,
                  action=action if action in self.labels else '')

    v2_playbook_on_handler_task_start = v2_playbook_on_task_start

    def v2_runner_on_start(self, host, task):
        self.host_event('run', host)

    def result_event(self, kind, result, outcome=''):
        # Newer ansible-core exposes public properties. Old releases use _host.
        host = getattr(result, 'host', None)
        task = getattr(result, 'task', None) or getattr(result, '_task', None)
        node = ''
        fields = {}
        if task is not None and not task.no_log:
            data = getattr(result, 'result', None)
            if data is None:
                data = result._result
            if not data.get('_ansible_no_log') and not data.get('censored'):
                action = (task.action or '').split('.')[-1]
                fields = result_fields(task, action, data)
                if action == 'debug' and isinstance(data.get('msg'), str):
                    # Only public literal messages. Never echo rendered variables.
                    arg = source_fields(task).get(task.action)
                    if isinstance(arg, dict) and arg.get('msg') == data['msg']:
                        fields['message'] = item_part(data['msg'])
                if outcome:
                    fields['outcome'] = outcome
                    item = item_text(task, action, data)
                    if item:
                        fields['item'] = item
                        fields.pop('path', None)
                if kind in ('ok', 'changed') and task.name == 'build node identity' and action == 'set_fact':
                    node = node_label((data.get('ansible_facts') or {}).get('nodename'))
        self.host_event(kind, host if host is not None else result._host, node, **fields)

    def v2_runner_on_ok(self, result):
        self.result_event('changed' if result.is_changed() else 'ok', result)

    def v2_runner_item_on_ok(self, result):
        self.result_event('item', result, 'changed' if result.is_changed() else 'ok')

    def v2_runner_item_on_failed(self, result):
        self.result_event('item', result, 'failed')

    def v2_runner_item_on_skipped(self, result):
        self.result_event('item', result, 'skipped')

    def v2_runner_on_skipped(self, result):
        self.result_event('skip', result)

    def v2_runner_on_failed(self, result, ignore_errors=False):
        self.result_event('ignored' if ignore_errors else 'failed', result)

    def v2_runner_on_unreachable(self, result):
        self.result_event('unreachable', result)

    def v2_runner_retry(self, result):
        self.result_event('retry', result)

    def v2_playbook_on_stats(self, stats):
        totals = dict.fromkeys(('ok', 'changed', 'skipped', 'failures',
                                'unreachable', 'ignored', 'rescued'), 0)
        for host in stats.processed:
            summary = stats.summarize(host)
            for key in totals:
                totals[key] += summary.get(key, 0)
        self.emit('recap', hosts=len(stats.processed), **totals)
