import { total } from './cart.js';
const cart = [{ price: 5, count: 3 }];
document.getElementById('sum').textContent = `${total(cart)} EUR`;
