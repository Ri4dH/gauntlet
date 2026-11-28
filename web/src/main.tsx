import { render } from 'preact';
import { Store } from './state/store';
import { App, parseParams } from './ui/app';
import './styles.css';

const store = new Store();
render(<App store={store} params={parseParams(location.search)} />, document.getElementById('app')!);
