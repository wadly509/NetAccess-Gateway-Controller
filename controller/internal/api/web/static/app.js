// The only script of the dashboard besides htmx: the Content-Security-Policy
// forbids inline handlers.
document.addEventListener("click", function (e) {
  if (e.target.closest("[data-print]")) window.print();
});
