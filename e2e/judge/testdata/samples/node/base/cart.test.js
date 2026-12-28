import test from 'node:test';
import assert from 'node:assert/strict';
import { total } from './cart.js';

test('adds price times count', () => assert.equal(total([{ price: 5, count: 3 }, { price: 2, count: 1 }]), 17));
test('an empty cart costs nothing', () => assert.equal(total([]), 0));
