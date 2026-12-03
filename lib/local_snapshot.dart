import 'dart:convert';

import 'package:shared_preferences/shared_preferences.dart';

import 'local_encoder.dart';
import 'local_preferences.dart';

class LocalSnapshot {
  LocalSnapshot(
    this.preferences, {
    this.reloadPreferences = reloadLocalPreferences,
  }) {
    reloadValues();
  }
  LocalSnapshot.empty(
    this.preferences, {
    this.reloadPreferences = reloadLocalPreferences,
  });

  static const storageKey = 'localSnapshot.v1';
  static const libraryKeys = {
    'history',
    'favorites',
    'followStates',
    'seriesCandidates',
    'mediaHistory',
    'watchStats',
    'source',
    'hideVip',
    'playback',
    'downloadPreferences',
    'catalogView',
    'recentSearches',
    'lanRecords',
    'lanSettings',
    'lanReceipts',
  };
  static const globalKeys = {
    'profiles',
    'activeProfile',
    'displayMode',
    'themeMode',
    'interfaceStyle',
    'autoExport',
    'exportPosters',
    'forceLogin',
    'greenMode',
    'fullMode',
    'exportDirectory',
    'storagePromptShown',
    'liveActivated',
    'sourceSwitches',
  };
  final SharedPreferences preferences;
  final PreferencesReloader reloadPreferences;
  final SnapshotEncoder encoder = SnapshotEncoder();
  Map<String, Object> _values = {};

  static bool owns(String key) =>
      globalKeys.contains(key) ||
      libraryKeys.contains(key) ||
      RegExp(
        r'^profile\.[a-zA-Z0-9_-]{1,64}\.(history|favorites|followStates|seriesCandidates|mediaHistory|watchStats|source|hideVip|playback|downloadPreferences|catalogView|recentSearches|lanRecords|lanSettings|lanReceipts)$',
      ).hasMatch(key);

  Map<String, Object> get values => Map.of(_values);
  String? getString(String key) {
    final value = _values[key];
    return value is String ? value : null;
  }

  bool? getBool(String key) {
    final value = _values[key];
    if (value is bool) return value;
    return value != null && key == 'fullMode' ? false : null;
  }

  void reloadValues() {
    final raw = preferences.getString(storageKey);
    if (raw == null) {
      _values = {
        for (final key in preferences.getKeys().where(owns))
          key: preferences.get(key)!,
      };
      _validate(_values);
      return;
    }
    final decoded = jsonDecode(raw) as Map;
    if (decoded['version'] != 1 || decoded['values'] is! Map) {
      throw const FormatException('本地配置快照无效');
    }
    final values = <String, Object>{};
    for (final entry in (decoded['values'] as Map).entries) {
      if (entry.key is! String || !owns(entry.key as String)) {
        throw const FormatException('本地配置字段无效');
      }
      if (entry.value == null) {
        if ({'profiles', 'activeProfile', 'forceLogin'}.contains(entry.key)) {
          throw const FormatException('本地登录配置字段无效');
        }
        if (entry.key == 'fullMode') values['fullMode'] = false;
        continue;
      }
      values[entry.key as String] = entry.value as Object;
    }
    if (!values.containsKey('profiles')) {
      throw const FormatException('本地配置快照无效');
    }
    _validate(values);
    _values = values;
  }

  void _validate(Map<String, Object> values) {
    for (final entry in values.entries) {
      if (!owns(entry.key)) {
        throw const FormatException('本地配置字段无效');
      }
      final invalidLoginField = switch (entry.key) {
        'profiles' || 'activeProfile' => entry.value is! String,
        'forceLogin' => entry.value is! bool,
        _ => false,
      };
      if (invalidLoginField) {
        throw const FormatException('本地登录配置字段无效');
      }
    }
  }

  Future<bool> _restore(Object? value) => switch (value) {
    null => preferences.remove(storageKey),
    String value => preferences.setString(storageKey, value),
    bool value => preferences.setBool(storageKey, value),
    int value => preferences.setInt(storageKey, value),
    double value => preferences.setDouble(storageKey, value),
    List<String> value => preferences.setStringList(storageKey, value),
    _ => Future.value(false),
  };

  Future<void> commit(Map<String, Object> values) async {
    if (values.keys.any((key) => !owns(key))) throw StateError('无效的本地配置字段');
    final content = await encoder.encode(values);
    if (utf8.encode(content).length > 16 * 1024 * 1024) {
      throw StateError('本地记录超过保存上限，请先导出备份并清理记录');
    }
    final previous = preferences.get(storageKey);
    try {
      if (!await preferences.setString(storageKey, content)) {
        throw StateError('本地配置未能保存');
      }
    } catch (_) {
      try {
        await reloadPreferences(preferences);
        if (preferences.get(storageKey) != previous) {
          final restored = await _restore(previous);
          if (!restored) throw StateError('无法恢复原配置');
          await reloadPreferences(preferences);
          if (preferences.get(storageKey) != previous) {
            throw StateError('无法恢复原配置');
          }
        }
      } catch (_) {
        throw const SnapshotRecoveryRequired();
      }
      throw StateError('未能保存，原有记录已保留；请检查存储空间和权限后重试');
    }
    _values = Map.of(values);
  }
}

class SnapshotRecoveryRequired implements Exception {
  const SnapshotRecoveryRequired();
  @override
  String toString() => '无法确认本地配置保存结果，已锁定访问；请重新读取配置或恢复备份';
}
