"""Ansible v2 notification callback. No imports beyond Ansible and the stdlib."""
import fcntl
import json
import os

from ansible.plugins.callback import CallbackBase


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
        # One small atomic write per event. A stalled UI must never stall a play.
        fcntl.fcntl(3, fcntl.F_SETFL, fcntl.fcntl(3, fcntl.F_GETFL) | os.O_NONBLOCK)
        fcntl.fcntl(3, fcntl.F_SETFD, fcntl.FD_CLOEXEC)

    def emit(self, kind, **fields):
        self.seq += 1
        try:
            os.write(3, (json.dumps(dict(fields, kind=kind, seq=self.seq)) + '\n').encode())
        except OSError:
            pass

    def host_id(self, host):
        return self.hosts.setdefault(host.get_name(), len(self.hosts) + 1)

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
        self.emit('play', label=play.name if play.name in self.labels else '',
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
        name = task.name if task.name in self.labels else ''
        action = (task.action or '').split('.')[-1]
        self.emit('task', label=label, name=name, position=position,
                  action=action if action in self.labels else '')

    v2_playbook_on_handler_task_start = v2_playbook_on_task_start

    def v2_runner_on_start(self, host, task):
        self.emit('run', host=self.host_id(host))

    def result_event(self, kind, result):
        # Newer ansible-core exposes public properties. Old releases use _host.
        host = getattr(result, 'host', None)
        self.emit(kind, host=self.host_id(host if host is not None else result._host))

    def v2_runner_on_ok(self, result):
        self.result_event('changed' if result.is_changed() else 'ok', result)

    def v2_runner_item_on_ok(self, result):
        self.result_event('item', result)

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
