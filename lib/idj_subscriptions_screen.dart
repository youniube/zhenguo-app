import 'package:flutter/material.dart';

import 'app_notice.dart';
import 'core_bridge.dart';
import 'idj_sources.dart';
import 'local_store.dart';

class IdjSubscriptionsScreen extends StatefulWidget {
  const IdjSubscriptionsScreen({
    super.key,
    required this.repository,
    required this.store,
  });

  final AppRepository repository;
  final LocalStore store;

  @override
  State<IdjSubscriptionsScreen> createState() => _IdjSubscriptionsScreenState();
}

class _IdjSubscriptionsScreenState extends State<IdjSubscriptionsScreen> {
  late final TextEditingController _address = TextEditingController(
    text:
        widget.repository.idjPlugins.firstOrNull?.subscription ??
        idjSubscriptionUrl,
  );
  IdjSubscription? _subscription;
  String _loadedUrl = '';
  String? _error;
  bool _busy = false;

  @override
  void dispose() {
    _address.dispose();
    super.dispose();
  }

  Future<void> _run(Future<void> Function() action) async {
    if (_busy) return;
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      await action();
    } catch (error) {
      if (mounted) setState(() => _error = error.toString());
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  Future<void> _inspect() => _run(() async {
    final url = _address.text.trim();
    final subscription = await widget.repository.inspectIdjSubscription(url);
    if (!mounted) return;
    setState(() {
      _loadedUrl = url;
      _subscription = subscription;
    });
  });

  Future<void> _change(String command, IdjEntry entry) => _run(() async {
    await widget.repository.changeIdjPlugin(command, entry.id, url: _loadedUrl);
    if (mounted) {
      AppNotice.show(
        context,
        command == 'remove'
            ? '已移除${entry.name}'
            : '已安装${entry.name} ${entry.version}',
      );
    }
  });

  @override
  Widget build(BuildContext context) => ListenableBuilder(
    listenable: widget.store,
    builder: (context, _) {
      final allowed =
          !widget.store.locked &&
          widget.store.profile.admin &&
          widget.store.fullMode;
      final greenMode = widget.store.greenMode;
      final installed = {
        for (final plugin in widget.repository.idjPlugins)
          if (!greenMode || !plugin.entry.adult) plugin.entry.id: plugin,
      };
      final allEntries = _subscription?.entries ?? const <IdjEntry>[];
      final visible = allEntries
          .where((entry) => !greenMode || !entry.adult)
          .toList();
      final indexed = visible.map((entry) => entry.id).toSet();
      final extras = installed.values.where(
        (item) => !indexed.contains(item.entry.id),
      );
      return Scaffold(
        appBar: AppBar(title: const Text('i短剧订阅')),
        body: !allowed
            ? const Center(child: Text('请使用真果鉴管理员账号管理订阅'))
            : Center(
                child: ConstrainedBox(
                  constraints: const BoxConstraints(maxWidth: 880),
                  child: ListView(
                    padding: const EdgeInsets.all(20),
                    children: [
                      TextField(
                        controller: _address,
                        enabled: !_busy,
                        keyboardType: TextInputType.url,
                        autocorrect: false,
                        decoration: const InputDecoration(
                          labelText: '订阅地址',
                          border: OutlineInputBorder(),
                        ),
                        onChanged: (_) => setState(() {
                          _subscription = null;
                          _error = null;
                        }),
                        onSubmitted: (_) => _inspect(),
                      ),
                      const SizedBox(height: 12),
                      Align(
                        alignment: Alignment.centerLeft,
                        child: FilledButton.icon(
                          onPressed: _busy ? null : _inspect,
                          icon: const Icon(Icons.sync_rounded),
                          label: Text(_subscription == null ? '读取订阅' : '刷新订阅'),
                        ),
                      ),
                      if (_busy)
                        const Padding(
                          padding: EdgeInsets.symmetric(vertical: 12),
                          child: LinearProgressIndicator(),
                        ),
                      if (_error case final error?)
                        Padding(
                          padding: const EdgeInsets.only(top: 12),
                          child: Text(
                            error,
                            style: TextStyle(
                              color: Theme.of(context).colorScheme.error,
                            ),
                          ),
                        ),
                      if (_subscription case final subscription?) ...[
                        const SizedBox(height: 16),
                        Text(
                          '${subscription.name.isEmpty ? '订阅插件' : subscription.name} · ${visible.length} 个',
                          style: Theme.of(context).textTheme.titleMedium,
                        ),
                        if (allEntries.length > visible.length)
                          Text(
                            '绿色模式已隐藏 ${allEntries.length - visible.length} 个插件',
                          ),
                        for (final entry in visible)
                          _entryTile(
                            entry,
                            installed[entry.id],
                            fromIndex: true,
                          ),
                      ],
                      if (extras.isNotEmpty) ...[
                        const SizedBox(height: 16),
                        Text(
                          '已安装',
                          style: Theme.of(context).textTheme.titleMedium,
                        ),
                        for (final plugin in extras)
                          _entryTile(plugin.entry, plugin, fromIndex: false),
                      ],
                    ],
                  ),
                ),
              ),
      );
    },
  );

  Widget _entryTile(
    IdjEntry entry,
    IdjPlugin? installed, {
    required bool fromIndex,
  }) {
    final canUpdate =
        fromIndex &&
        installed != null &&
        entry.newerThan(installed.entry.version);
    final install = fromIndex && installed == null;
    return ListTile(
      contentPadding: EdgeInsets.zero,
      title: Text(entry.name),
      subtitle: Text(
        [
          if (installed != null) '已安装 ${installed.entry.version}',
          if (install || canUpdate) '订阅版本 ${entry.version}',
          if (entry.description.isNotEmpty) entry.description,
        ].join('\n'),
        maxLines: 3,
        overflow: TextOverflow.ellipsis,
      ),
      trailing: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          if (install || canUpdate)
            TextButton(
              onPressed: _busy ? null : () => _change('install', entry),
              child: Text(install ? '安装' : '更新'),
            ),
          if (installed != null)
            IconButton(
              tooltip: '移除${entry.name}',
              onPressed: _busy ? null : () => _change('remove', entry),
              icon: const Icon(Icons.remove_circle_outline_rounded),
            ),
        ],
      ),
    );
  }
}
