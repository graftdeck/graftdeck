import React, {useState} from 'react';
import {AppRegistry, Pressable, Text, View} from 'react-native';

function Counter() {
  const [taps, setTaps] = useState(0);
  return (
    <View style={{flex: 1, alignItems: 'center', justifyContent: 'center'}}>
      <Text testID="status">{`Tapped ${taps} times`}</Text>
      <Pressable
        accessibilityRole="button"
        testID="tap"
        onPress={() => setTaps(count => count + 1)}
        style={{padding: 16}}>
        <Text>Tap me</Text>
      </Pressable>
    </View>
  );
}

AppRegistry.registerComponent('HelloDetox', () => Counter);
