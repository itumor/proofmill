import { total } from './cart.js';
document.getElementById('sum').textContent = total([{ price: 5, count: 3 }]);
