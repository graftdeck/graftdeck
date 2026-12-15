import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hello_flutter/main.dart';
import 'package:patrol/patrol.dart';

void main() {
  patrolTest('counter shows Tapped 3 times', ($) async {
    await $.pumpWidgetAndSettle(const MaterialApp(home: Counter()));
    final tap = $(const Key('tap'));
    final status = $(const Key('status'));
    expect($.tester.widget<Text>(status).data, 'Tapped 0 times');

    for (var i = 0; i < 3; i++) {
      await tap.tap();
    }

    expect($.tester.widget<Text>(status).data, 'Tapped 3 times');
  });
}
