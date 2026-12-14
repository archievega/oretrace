import Foundation

@main
struct PolicyTests {
    static func main() throws {
        let data = Data(#"{"Version":1,"UID":501,"Apps":["/Applications/Chat.app"]}"#.utf8)
        let policy = GuardPolicy.decode(data)!
        let marker = GuardPolicy.marker(data)
        precondition(marker == Data([0xfd,0x74,0x6f,0x72,0x67,0x55,0x8e,0xce,0x6c,0x84,0x2b,0x39,0x64,0x3d,0xac,0xea]))
        let selected = GuardPolicy.Identity(uid:501,path:"/Applications/Chat.app/Contents/MacOS/Chat")
        let browser = GuardPolicy.Identity(uid:501,path:"/Applications/Chat.app.backup/Web")
        let other = GuardPolicy.Identity(uid:502,path:selected.path)
        let worker = GuardPolicy.Identity(uid:501,path:"/Applications/Chat.app/Contents/Frameworks/Child.app/Contents/MacOS/Child")
        precondition(policy.classify(source:browser,process:other) == .allow)
        precondition(policy.classify(source:selected,process:browser) == .inspect)
        precondition(policy.classify(source:nil,process:worker) == .inspect)
        precondition(policy.classify(source:nil,process:.init(uid:501,path:nil)) == .deny)
        precondition(policy.classify(source:nil,process:nil) == .allow)
        for apps in [[], ["A.app"], ["/X.app","/X.app"], ["/App.app/../X.app"], ["/usr/bin/something"]] {
            precondition(!GuardPolicy(uid:501,apps:apps).valid)
        }
        let stored = GuardSnapshot(Enabled:true,Policy:data)
        precondition(stored.apps == policy.Apps)
        precondition(stored.revision != GuardSnapshot(Enabled:false,Policy:data).revision)
        let link = GuardLink(name:"utun8",addresses:[GuardLink.v4,GuardLink.v6,marker])
        let wifi = Data([192,168,0,9])
        precondition(!GuardLink.canInspect([],marker:marker,local:nil))
        precondition(GuardLink.canInspect([link],marker:marker,local:nil))
        precondition(!GuardLink.canSend([link],marker:marker,local:nil))
        precondition(!GuardLink.canSend([link],marker:marker,local:wifi))
        // Same socket before and after the tunnel disappears.
        precondition(GuardLink.canSend([link],marker:marker,local:GuardLink.v4))
        precondition(!GuardLink.canSend([],marker:marker,local:GuardLink.v4))
        for local in [GuardLink.v4,GuardLink.v6,marker] {
            precondition(link.matches(marker,local:local))
            precondition(!GuardLink(name:"en0",addresses:link.addresses).matches(marker,local:local))
            for ip in link.addresses {
                precondition(!GuardLink(name:"utun8",addresses:link.addresses.subtracting([ip])).matches(marker,local:local))
            }
        }
        let updated = try JSONEncoder().encode(GuardPolicy(uid:501,apps:["/Applications/Mail.app"]))
        precondition(!link.matches(GuardPolicy.marker(updated),local:GuardLink.v4))
        precondition(!link.matches(marker,local:wifi))
        print("Guard policy, attribution, marker, offline and stale tunnel checks passed")
    }
}
