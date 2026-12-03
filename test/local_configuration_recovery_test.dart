import 'dart:convert';
import 'dart:io';

import 'package:duanju_app/local_preferences.dart';
import 'package:duanju_app/local_profiles.dart';
import 'package:duanju_app/local_snapshot.dart';
import 'package:duanju_app/local_store.dart';
import 'package:duanju_app/models.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:path_provider_windows/path_provider_windows.dart';
import 'package:shared_preferences/shared_preferences.dart';
import 'package:shared_preferences_platform_interface/shared_preferences_platform_interface.dart';
import 'package:shared_preferences_windows/shared_preferences_windows.dart';

class RecoveryFixturePath extends PathProviderWindows {
  RecoveryFixturePath(this.path);
  final String path;

  @override
  Future<String?> getApplicationSupportPath() async => path;
}

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();
  const admin = LocalProfile(id: 'default', name: '管理员', admin: true);
  const protectedAdmin = LocalProfile(
    id: 'default',
    name: '管理员',
    admin: true,
    salt: '11111111111111111111111111111111',
    pinHash: 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
  );
  const drama = Drama(id: 'hongguo:1', source: 'hongguo', title: '合成追剧');

  Future<LocalStore> create(Map<String, Object> initial) async {
    SharedPreferences.resetStatic();
    SharedPreferences.setMockInitialValues(initial);
    final store = LocalStore(await SharedPreferences.getInstance());
    addTearDown(store.dispose);
    return store;
  }

  Map<String, Object> snapshot(Map<String, Object?> values) => {
    LocalSnapshot.storageKey: jsonEncode({'version': 1, 'values': values}),
  };

  test(
    'legacy source switches preserve raw records without overriding current permissions',
    () async {
      final values = <String, Object>{
        'profiles': jsonEncode([admin.toJson()]),
        'activeProfile': 'default',
        'source': 'hongguo',
        'sourceSwitches': jsonEncode({
          'hongguo': false,
          'huangdou': true,
          'future-source': true,
        }),
        'history': jsonEncode([
          for (final source in ['hongguo', 'huangdou'])
            WatchEntry(
              drama: Drama(id: '$source:1', source: source, title: '合成历史'),
              episode: 2,
              position: 35,
              duration: 100,
              updatedAt: DateTime.utc(2026, 10, 1),
            ).toJson(),
        ]),
        'recentSearches': jsonEncode(['合成搜索']),
      };
      final store = await create(snapshot(values));
      expect(store.configurationError, isNull);
      expect(store.locked, isFalse);
      expect(store.profile.admin, isTrue);
      expect(store.allowsSource('hongguo'), isTrue);
      expect(store.allowsSource('huangdou'), isFalse);
      expect(store.allowsSource('future-source'), isFalse);
      expect(store.source, 'hongguo');
      expect(store.history.single.drama.source, 'hongguo');
      expect(store.history.single.position, 35);
      expect(store.recentSearches, ['合成搜索']);
      final backup = store.validateBackup(await store.exportBackup());
      expect(
        ((backup['libraries'] as Map)['default'] as Map)['history'],
        hasLength(2),
      );
      await store.setThemeMode('dark');
      final saved =
          (jsonDecode(store.preferences.getString(LocalSnapshot.storageKey)!)
                  as Map)['values']
              as Map;
      for (final entry in values.entries) {
        expect(saved[entry.key], entry.value);
      }
      final restarted = LocalStore(store.preferences);
      addTearDown(restarted.dispose);
      expect(restarted.configurationError, isNull);
      expect(restarted.locked, isFalse);
      expect(restarted.history.single.position, 35);
      expect(restarted.recentSearches, ['合成搜索']);
      expect(restarted.themeMode, 'dark');
    },
  );

  test('unrecognized snapshot fields still require recovery', () async {
    final store = await create(
      snapshot({
        'profiles': jsonEncode([admin.toJson()]),
        'sourceSwitches': '{}',
        'unrecognizedConfiguration': 'synthetic-value',
      }),
    );
    expect(store.configurationError, isNotNull);
    expect(store.locked, isTrue);
    expect(store.sources, isEmpty);
  });

  test(
    'unavailable source permissions survive restart and profile edits without granting access',
    () async {
      final store = await create({
        'profiles': jsonEncode([
          protectedAdmin.toJson(),
          const LocalProfile(
            id: 'viewer',
            name: '访客',
            sources: ['hongguo', 'future-source'],
            download: false,
          ).toJson(),
        ]),
        'activeProfile': 'viewer',
      });
      expect(store.configurationError, isNull);
      expect(store.sources.map((source) => source.id), ['hongguo']);
      expect(store.allowsSource('future-source'), isFalse);
      expect(store.canDownload, isFalse);
      expect(store.profile.sources, ['hongguo', 'future-source']);
      expect(store.exportRecoveryData, throwsStateError);
      final single = await create({
        'profiles': jsonEncode([
          {
            ...admin.toJson(),
            'sources': ['future-source'],
          },
        ]),
      });
      await single.saveProfile(
        id: 'default',
        name: '新名字',
        sources: ['future-source'],
        download: true,
      );
      final restarted = LocalStore(single.preferences);
      addTearDown(restarted.dispose);
      expect(restarted.configurationError, isNull);
      expect(restarted.profile.sources, ['future-source']);
      expect(restarted.allowsSource('future-source'), isFalse);
      await expectLater(
        single.saveProfile(
          id: 'default',
          name: '新名字',
          sources: ['another-future-source'],
          download: true,
        ),
        throwsStateError,
      );
      final backup = await single.exportBackup();
      expect(single.validateBackup(backup)['profiles'], isNotEmpty);
    },
  );

  for (final id in ['../escape', 'https://example.test', '', 'bad source']) {
    test('malformed source permission remains rejected: $id', () async {
      final store = await create({
        'profiles': jsonEncode([
          {
            ...admin.toJson(),
            'sources': [id],
          },
        ]),
      });
      expect(store.configurationError, isNotNull);
      expect(store.locked, isTrue);
    });
  }

  for (final useSnapshot in [false, true]) {
    test(
      'ordinary preference type errors keep users, favorites and raw records: snapshot=$useSnapshot',
      () async {
        final values = <String, Object>{
          'profiles': jsonEncode([admin.toJson()]),
          'favorites': jsonEncode([drama.toJson()]),
          'themeMode': false,
          'interfaceStyle': 7,
          'history': 7,
          'hideVip': 'false',
          'playback': false,
          'greenMode': false,
          'fullMode': 'invalid',
          'autoExport': 'invalid',
        };
        final store = await create(useSnapshot ? snapshot(values) : values);
        expect(store.configurationError, isNull);
        expect(store.locked, isFalse);
        expect(store.themeMode, 'system');
        expect(store.interfaceStyle, 'glass');
        expect(store.hideVip, isTrue);
        expect(store.fullMode, isFalse);
        expect(store.allowsSource('huangdou'), isFalse);
        expect(store.history, isEmpty);
        expect(store.favorites.single.id, drama.id);
        expect(store.autoExport, isFalse);
        await store.setThemeMode('dark');
        final stored =
            jsonDecode(store.preferences.getString(LocalSnapshot.storageKey)!)
                as Map;
        final savedValues = stored['values'] as Map;
        expect(savedValues['history'], 7);
        expect(savedValues['interfaceStyle'], 7);
        expect(savedValues['profiles'], values['profiles']);
        expect(savedValues['favorites'], values['favorites']);
        final restarted = LocalStore(store.preferences);
        addTearDown(restarted.dispose);
        expect(restarted.themeMode, 'dark');
        expect(restarted.configurationError, isNull);
        expect(restarted.favorites.single.id, drama.id);
      },
    );
  }

  test(
    'null ordinary preferences use safe defaults without locking identities',
    () async {
      final store = await create(
        snapshot({
          'profiles': jsonEncode([admin.toJson()]),
          'themeMode': null,
          'fullMode': null,
          'greenMode': false,
        }),
      );
      expect(store.configurationError, isNull);
      expect(store.themeMode, 'system');
      expect(store.fullMode, isFalse);
      expect(store.allowsSource('huangdou'), isFalse);
    },
  );

  for (final key in ['profiles', 'activeProfile', 'forceLogin']) {
    test('login field type errors still lock access: $key', () async {
      final store = await create(
        snapshot({
          'profiles': jsonEncode([protectedAdmin.toJson()]),
          'activeProfile': 'default',
          'forceLogin': true,
          key: key == 'forceLogin' ? 'false' : false,
        }),
      );
      expect(store.configurationError, contains('无法验证'));
      expect(store.locked, isTrue);
      expect(store.sources, isEmpty);
      expect(store.profile.admin, isFalse);
    });
  }

  test(
    'unknown sources never bypass malformed administrator credentials',
    () async {
      final store = await create({
        'sourceSwitches': '{}',
        'profiles': jsonEncode([
          {
            ...protectedAdmin.toJson(),
            'salt': 'invalid',
            'sources': ['future-source'],
          },
        ]),
      });
      expect(store.configurationError, isNotNull);
      expect(store.locked, isTrue);
    },
  );

  test(
    'Windows reread reads disk, preserves unrelated keys and still saves to the same file',
    () async {
      debugDefaultTargetPlatformOverride = TargetPlatform.windows;
      addTearDown(() => debugDefaultTargetPlatformOverride = null);
      final directory = await Directory.systemTemp.createTemp(
        'zgj-recovery-fixture-',
      );
      addTearDown(() async {
        final root = (await Directory.systemTemp.resolveSymbolicLinks())
            .replaceAll('\\', '/')
            .toLowerCase();
        final target = (await directory.resolveSymbolicLinks())
            .replaceAll('\\', '/')
            .toLowerCase();
        if (!target.startsWith('$root/zgj-recovery-fixture-'))
          throw StateError('Invalid fixture cleanup target');
        await directory.delete(recursive: true);
      });
      final file = File('${directory.path}/shared_preferences.json');
      await file.writeAsString(jsonEncode({'flutter.profiles': 'broken'}));
      SharedPreferencesWindows freshPlatform() =>
          SharedPreferencesWindows()
            ..pathProvider = RecoveryFixturePath(directory.path);
      SharedPreferences.resetStatic();
      SharedPreferencesStorePlatform.instance = freshPlatform();
      final store = LocalStore(
        await SharedPreferences.getInstance(),
        reloadPreferences: (preferences) =>
            reloadLocalPreferences(preferences, windowsFactory: freshPlatform),
      );
      addTearDown(store.dispose);
      expect(store.configurationError, isNotNull);
      await file.writeAsString(
        jsonEncode({
          'flutter.profiles': jsonEncode([admin.toJson()]),
          'flutter.favorites': jsonEncode([drama.toJson()]),
          'flutter.plugin_secret': 'synthetic-preserved-value',
        }),
      );
      await store.reload();
      expect(store.configurationError, isNull);
      expect(store.favorites.single.id, drama.id);
      expect(
        store.preferences.getString('plugin_secret'),
        'synthetic-preserved-value',
      );
      await store.setThemeMode('dark');
      final disk = jsonDecode(await file.readAsString()) as Map;
      expect(disk['flutter.plugin_secret'], 'synthetic-preserved-value');
      expect(
        ((jsonDecode(disk['flutter.localSnapshot.v1'] as String)
                as Map)['values']
            as Map)['themeMode'],
        'dark',
      );
      final changed =
          jsonDecode(disk['flutter.localSnapshot.v1'] as String) as Map;
      (changed['values'] as Map)['profiles'] = jsonEncode([
        protectedAdmin.toJson(),
      ]);
      disk['flutter.localSnapshot.v1'] = jsonEncode(changed);
      await file.writeAsString(jsonEncode(disk));
      await store.reload();
      expect(store.configurationError, isNull);
      expect(store.locked, isTrue);
      expect(store.sources, isEmpty);
      await file.writeAsString('{broken');
      await expectLater(store.reload(), throwsStateError);
      expect(store.locked, isTrue);
      expect(store.configurationError, contains('无法重新读取'));
      expect(await file.readAsString(), '{broken');
    },
  );
}
