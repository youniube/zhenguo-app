import 'source_capabilities.dart';

const idjSubscriptionUrl =
    'https://my-name-is-alan.github.io/idj-plugins/subscription.json';

class IdjEntry {
  const IdjEntry({
    required this.id,
    required this.name,
    required this.description,
    required this.version,
    required this.adult,
  });

  final String id;
  final String name;
  final String description;
  final String version;
  final bool adult;

  factory IdjEntry.fromJson(Map<String, dynamic> json) => IdjEntry(
    id: json['id'] as String,
    name: json['name'] as String,
    description: json['description'] as String,
    version: json['version'] as String,
    adult: json['adult'] == true,
  );

  bool newerThan(String installed) {
    final current = version.split('.').map(int.parse).toList();
    final previous = installed.split('.').map(int.parse).toList();
    for (var i = 0; i < current.length; i++) {
      final comparison = current[i].compareTo(previous[i]);
      if (comparison != 0) return comparison > 0;
    }
    return false;
  }
}

class IdjPlugin {
  const IdjPlugin(
    this.entry,
    this.source,
    this.subscription,
    this.capabilities,
  );

  final IdjEntry entry;
  final String source;
  final String subscription;
  final SourceCapabilities capabilities;

  factory IdjPlugin.fromJson(Map<String, dynamic> json) => IdjPlugin(
    IdjEntry.fromJson(json),
    json['source'] as String,
    json['subscription'] as String,
    SourceCapabilities.fromJson(
      Map<String, dynamic>.from(json['capabilities'] as Map),
    ),
  );
}

class IdjSubscription {
  const IdjSubscription(this.name, this.entries);

  final String name;
  final List<IdjEntry> entries;

  factory IdjSubscription.fromJson(Map<String, dynamic> json) =>
      IdjSubscription(json['name'] as String, [
        for (final item in json['entries'] as List)
          IdjEntry.fromJson(Map<String, dynamic>.from(item as Map)),
      ]);
}
