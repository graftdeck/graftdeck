import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hello_flutter/main.dart' as app;
import 'package:integration_test/integration_test.dart';

void main() {
  IntegrationTestWidgetsFlutterBinding.ensureInitialized();

  testWidgets('counter shows Tapped 3 times', (tester) async {
    app.main();
    await tester.pumpAndSettle();
    final tap = find.byKey(const Key('tap'));
    final status = find.byKey(const Key('status'));
    expect(tester.widget<Text>(status).data, 'Tapped 0 times');

    for (var i = 0; i < 3; i++) {
      await tester.tap(tap);
      await tester.pumpAndSettle();
    }

    expect(tester.widget<Text>(status).data, 'Tapped 3 times');
  });
}
