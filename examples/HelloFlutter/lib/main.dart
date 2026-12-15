import 'package:flutter/material.dart';

void main() => runApp(const MaterialApp(home: Counter()));

class Counter extends StatefulWidget {
  const Counter({super.key});

  @override
  State<Counter> createState() => _CounterState();
}

class _CounterState extends State<Counter> {
  int taps = 0;

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      body: Center(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            Text('Tapped $taps times', key: const Key('status')),
            ElevatedButton(
              key: const Key('tap'),
              onPressed: () => setState(() => taps++),
              child: const Text('Tap me'),
            ),
          ],
        ),
      ),
    );
  }
}
