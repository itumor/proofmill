import { total } from './cart.js';
document.getElementById('total').textContent = total([{ price: 5, count: 3 }]);
