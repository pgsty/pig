"""A final receipt and optional tag events, without task bodies or loop values."""
import json
import os
import re
from ansible.plugins.callback import CallbackBase


# A successful config check or include is not a reload. Export only fixed
# milestone IDs, including for no_log tasks, independently of the UI stream.
ACTIONS = {
    'template': {'pg_hba', 'pgbouncer_hba', 'pg_conf', 'pg_service_config',
                 'redis_config', 'etcd_conf', 'node_ntp_config', 'nginx_config'},
    'systemd': {'pgbouncer_reload', 'patroni_reload', 'pg_service_reload',
                'pgbouncer', 'etcd_launch', 'node_ntp_launch', 'nginx_reload'},
    'shell': {'pg_reload', 'redis_launch', 'pg_user_drop', 'pg_db_drop', 'pg_db_create'},
    'script': {'pg_user_drop'},
    'command': {'pg_user_create'},
    'copy': {'etcd_cert_copy'},
    'package': {'node_pkg_extra'},
}


class CallbackModule(CallbackBase):
    CALLBACK_VERSION = 2.0
    CALLBACK_TYPE = 'stdout'
    CALLBACK_NAME = 'pig_receipt'

    def __init__(self):
        super().__init__()
        self.evidence = None
        self.work = {}
        self.completed = {}
        self.progress = os.environ.get('PIG_MODULE_PROGRESS') == '1'
        self.task_ids = {}
        self.sequence = 0

    def emit(self, kind, task, host=None):
        if not self.progress:
            return
        self.sequence += 1
        key = getattr(task, '_uuid', None)
        if kind == 'task':
            self.task_ids[key] = self.sequence
        event = dict(kind=kind, seq=self.sequence, task=self.task_ids.get(key, 0))
        if host is not None:
            event['host'] = host.get_name()
        if kind == 'task':
            # PIG matches these against the selected play's fixed tag table.
            event['tags'] = [t for t in (task.tags or ()) if isinstance(t, str)
                             and re.fullmatch(r'[A-Za-z0-9_-]{1,64}', t)][:32]
            event['protected'] = bool(task.no_log)
            if not task.no_log:
                event['action'] = (task.action or '').split('.')[-1]
        print('PIG_EVENT ' + json.dumps(event, separators=(',', ':')), flush=True)

    def v2_playbook_on_task_start(self, task, is_conditional=False):
        self.emit('task', task)

    v2_playbook_on_handler_task_start = v2_playbook_on_task_start

    def v2_runner_on_start(self, host, task):
        self.emit('run', task, host)

    def v2_runner_on_skipped(self, result):
        self.emit('skip', result._task, result._host)

    def v2_runner_on_failed(self, result, ignore_errors=False):
        self.emit('ignored' if ignore_errors else 'failed', result._task, result._host)

    def v2_runner_on_unreachable(self, result):
        self.emit('unreachable', result._task, result._host)

    def v2_runner_retry(self, result):
        self.emit('retry', result._task, result._host)

    def v2_runner_item_on_ok(self, result):
        self.emit('item', result._task, result._host)

    v2_runner_item_on_failed = v2_runner_item_on_ok
    v2_runner_item_on_skipped = v2_runner_item_on_ok

    def v2_runner_on_ok(self, result):
        task = result._task
        self.emit('changed' if result.is_changed() else 'ok', task, result._host)
        if task.name == 'pig observation':
            self.evidence = result._result['msg']
        action = task.action.split('.')[-1]
        if action == 'systemd_service':
            action = 'systemd'
        if action not in ('assert', 'debug', 'set_fact', 'include_tasks', 'include_vars',
                          'include_role', 'meta', 'setup') and 'node_id' not in task.get_name():
            key = result._host.get_name()
            self.work[key] = self.work.get(key, 0) + 1
            tags = ACTIONS.get(action, set()).intersection(task.tags or ())
            if action == 'script' and not (task.args.get('_raw_params') or '').startswith('postgres/pg-drop-role '):
                tags = set()
            # Only the SQL task takes stdin. A pgpass helper can share the
            # command action and pg_user_create tag without applying any SQL.
            if 'pg_user_create' in tags and not task.args.get('stdin'):
                tags = set()
            if tags:
                self.completed.setdefault(key, set()).update(tags)

    def v2_playbook_on_stats(self, stats):
        ignored = sum(stats.summarize(h).get('ignored', 0) for h in stats.processed)
        receipt = dict(hosts=self.work, ignored=ignored, evidence=self.evidence,
                       completed={k: sorted(v) for k, v in self.completed.items()})
        if self.progress:
            receipt['events'] = self.sequence
        print('PIG_RECEIPT ' + json.dumps(receipt))
