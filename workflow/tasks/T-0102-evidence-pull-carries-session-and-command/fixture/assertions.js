// Saved local Postman CLI assertions for ?format=json (all synthetic sessions).
pm.test("HTTP export fixture succeeded", () => pm.response.to.have.status(200));
const rows = pm.response.json();
pm.test("additive command contract distinguishes known, empty and missing", () => {
  pm.expect(rows.length).to.eql(3);
  const bySession = Object.fromEntries(rows.map(row => [row.session_id, row]));
  pm.expect(bySession.known.machine).to.eql("fixture-machine");
  pm.expect(bySession.known.command).to.eql('fixture --target 192.0.2.1 --label "comma, value"');
  pm.expect(bySession["empty-command"].command).to.eql("");
  pm.expect(bySession.unknown.command).to.eql(null);
});
