import 'package:flutter/foundation.dart';
import 'package:shared_preferences/shared_preferences.dart';
import 'package:shared_preferences_platform_interface/shared_preferences_platform_interface.dart';
import 'package:shared_preferences_windows/shared_preferences_windows.dart';

typedef PreferencesReloader =
    Future<void> Function(SharedPreferences preferences);

Future<void> reloadLocalPreferences(
  SharedPreferences preferences, {
  SharedPreferencesWindows Function()? windowsFactory,
}) async {
  if (!kIsWeb &&
      defaultTargetPlatform == TargetPlatform.windows &&
      SharedPreferencesStorePlatform.instance is SharedPreferencesWindows) {
    SharedPreferencesStorePlatform.instance =
        (windowsFactory ?? SharedPreferencesWindows.new)();
  }
  await preferences.reload();
}
